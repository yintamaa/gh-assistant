package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/prompts"
	"github.com/yintamaa/gh-assistant/internal/risk"
	"github.com/yintamaa/gh-assistant/internal/scan"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// issueFor returns the issue for prompts, reading the body once per run. A
// read failure falls back to the title recorded at triage.
func (e *Engine) issueFor(ctx context.Context, jc *jobCtx) prompts.Issue {
	if jc.issue == nil {
		is := prompts.Issue{Repo: jc.job.Upstream, Number: jc.job.Issue, Title: jc.job.Title}
		if got, _, err := jc.gh.GetIssue(ctx, jc.job.Upstream, jc.job.Issue); err == nil {
			is.Title, is.Body = got.Title, got.Body
		} else {
			jc.job.Note(e.now(), jc.job.Stage, "could not read the issue body: %v", err)
		}
		jc.issue = &is
	}
	return *jc.issue
}

func (jc *jobCtx) promptProfile() prompts.Profile {
	return prompts.Profile{DefaultBranch: jc.prof.DefaultBranch, Language: jc.prof.Language, Commit: jc.prof.Commit, Verify: jc.prof.Verify}
}

// candidates returns the pinned execution and its fallbacks for role. For
// review, agents that differ from the implementer come first so the
// reviewer is independent whenever the pool allows it.
func candidates(job *state.Job, role string) []agents.Execution {
	var out []agents.Execution
	if e, ok := job.Executions[role]; ok {
		out = append(out, e)
	}
	out = append(out, job.Fallbacks[role]...)
	if role == "review" {
		impl := job.Executions["implement"]
		if job.Implementer != nil {
			impl = *job.Implementer
		}
		var diff, same []agents.Execution
		for _, e := range out {
			if e.Provider == impl.Provider && e.Model == impl.Model {
				same = append(same, e)
			} else {
				diff = append(diff, e)
			}
		}
		out = append(diff, same...)
	}
	return out
}

// agent runs role's pool on task and decodes the answer into out.
func (e *Engine) agent(ctx context.Context, jc *jobCtx, role string, task agents.Task, out any) (agents.Execution, error) {
	execs := candidates(jc.job, role)
	if len(execs) == 0 {
		return agents.Execution{}, block("no available agent for role %s; configure agents.%s and re-run", role, role)
	}
	if e.Agents == nil {
		return agents.Execution{}, block("agent runner not configured")
	}
	task.Role = role
	if task.Timeout == 0 {
		task.Timeout = e.AgentTimeout
	}
	if task.MaxTurns == 0 {
		task.MaxTurns = e.Cfg.Config.Budget.ClaudeMaxTurns
	}
	// The budget is checked before every pool entry (so a spent budget never
	// falls back to the next agent) and again on the result.
	task.Budget = func(spent agents.Usage) error { return e.checkBudget(jc.job, spent) }
	raw, used, attempts, err := e.Agents.Run(ctx, execs, task)
	for _, a := range attempts {
		at := e.now()
		if !a.At.IsZero() && e.Now == nil {
			at = a.At.UTC()
		}
		jc.job.Attempts = append(jc.job.Attempts, state.Attempt{Role: role, Agent: a.Agent, At: at, OK: a.OK, Error: a.Error, LogRef: a.Log, Usage: a.Usage, ByModel: a.ByModel, Session: a.Session})
	}
	if isBudget(err) {
		return agents.Execution{}, err
	}
	if berr := e.checkBudget(jc.job, agents.Usage{}); berr != nil {
		return agents.Execution{}, berr
	}
	if err != nil {
		last := ""
		if len(attempts) > 0 {
			last = attempts[len(attempts)-1].Error
		}
		if ctx.Err() != nil {
			return agents.Execution{}, ctx.Err()
		}
		return agents.Execution{}, block("%s: every agent failed (last: %s)", role, last)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return used, block("%s: %s returned an answer that does not match the schema: %v", role, used, err)
	}
	return used, nil
}

// ensureCheckout clones the upstream if needed and fetches its default
// branch.
func (e *Engine) ensureCheckout(ctx context.Context, jc *jobCtx) error {
	if jc.checkout == "" {
		return block("no checkout directory: set workdir or profile.checkout")
	}
	if !fileExists(jc.checkout) {
		if err := os.MkdirAll(filepath.Dir(jc.checkout), 0o755); err != nil {
			return err
		}
		if err := jc.gh.Clone(ctx, jc.prof.Upstream, jc.checkout); err != nil {
			return fmt.Errorf("clone %s: %w", jc.prof.Upstream, err)
		}
	}
	if err := e.checkOrigin(ctx, jc); err != nil {
		return err
	}
	return jc.gh.Fetch(ctx, jc.checkout, "origin", jc.prof.DefaultBranch)
}

// checkOrigin makes sure the checkout's origin is the profile's upstream,
// before anything is read from it or claimed on its behalf.
func (e *Engine) checkOrigin(ctx context.Context, jc *jobCtx) error {
	want := e.upstreamURL(jc.prof.Upstream)
	// The effective URL (after insteadOf rewriting) is what fetch uses.
	effective, err := jc.gh.RemoteURL(ctx, jc.checkout, "origin")
	if err == nil && sameRemote(effective, want) {
		return nil
	}
	return block("checkout %s fetches origin from %q, not %s; fix profile.checkout or the remote", jc.checkout, effective, jc.prof.Upstream)
}

// filters re-reads the issue and applies the scan hard filters, ignoring
// our own claim.
func (e *Engine) filters(ctx context.Context, jc *jobCtx) (ghx.Issue, []string, error) {
	is, st, err := jc.gh.GetIssue(ctx, jc.prof.Upstream, jc.job.Issue)
	if err != nil {
		return is, nil, err
	}
	if st != "OPEN" {
		return is, []string{"issue is " + strings.ToLower(st)}, nil
	}
	if is.CommentsTotal > len(is.Comments) {
		// The issue query only carries the latest comments; an older claim
		// must not be missed before posting ours.
		all, err := jc.gh.IssueComments(ctx, jc.prof.Upstream, jc.job.Issue)
		if err != nil {
			return is, nil, err
		}
		is.Comments = is.Comments[:0]
		for _, c := range all {
			is.Comments = append(is.Comments, ghx.Comment{Author: c.User.Login, AuthorAssociation: c.AuthorAssociation, Body: c.Body, CreatedAt: c.CreatedAt})
		}
		is.CommentsTotal = len(is.Comments)
	}
	c := scan.Evaluate(jc.job.Repo, jc.prof, is, scan.Options{Now: e.now(), Self: e.Identity.Login})
	var others []string
	for _, x := range c.Excluded {
		if !strings.Contains(x, " by you ") {
			others = append(others, x)
		}
	}
	return is, others, nil
}

func (e *Engine) triage(ctx context.Context, jc *jobCtx) error {
	job := jc.job
	is, excluded, err := e.filters(ctx, jc)
	if err != nil {
		return err
	}
	if len(excluded) > 0 {
		return discard("%s", strings.Join(excluded, "; "))
	}
	job.Title = is.Title
	jc.issue = &prompts.Issue{Repo: job.Upstream, Number: job.Issue, Title: is.Title, Body: is.Body}
	if err := e.ensureCheckout(ctx, jc); err != nil {
		return err
	}
	// Triage reads a throwaway detached worktree at origin/<default>, not the
	// checkout, whose working tree may be stale or on the user's own branch.
	// The snapshot path is unique to this run, so nothing else is ever
	// removed in its place.
	reserved, err := os.MkdirTemp(filepath.Dir(jc.checkout), fmt.Sprintf("%s-triage-%d-", filepath.Base(jc.checkout), job.Issue))
	if err != nil {
		return err
	}
	snapshot := reserved
	if err := os.Remove(reserved); err != nil { // git worktree add creates it
		return err
	}
	if err := jc.gh.WorktreeAddDetached(ctx, jc.checkout, snapshot, "origin/"+jc.prof.DefaultBranch); err != nil {
		return err
	}
	defer func() {
		if err := jc.gh.WorktreeRemove(ctx, jc.checkout, snapshot); err != nil {
			job.Note(e.now(), "triage", "could not remove snapshot %s: %v", snapshot, err)
		}
	}()
	prompt := prompts.Triage(prompts.Issue{Repo: job.Upstream, Number: job.Issue, Title: is.Title, Body: is.Body}, jc.promptProfile())
	var t state.Triage
	if _, err := e.agent(ctx, jc, "triage", agents.Task{Dir: snapshot, Prompt: prompt, Schema: prompts.TriageSchema}, &t); err != nil {
		return err
	}
	job.Triage = &t
	if !t.Fit {
		return discard("triage: %s", t.Reason)
	}
	job.Note(e.now(), "triage", "fit (%s): %s", t.Size, t.Reason)
	a := triageRisk(t)
	a = risk.Plan(a, is.Labels, t.Location, t.Size, jc.prof.RiskRules())
	if len(is.Labels) >= ghx.MaxIssueLabels {
		// The issue query reads a page of labels: a security or breaking label
		// may be among the rest.
		a.Raise(risk.High, fmt.Sprintf("issue has %d or more labels and not all were read", ghx.MaxIssueLabels))
	}
	job.Risk = &state.Risk{Level: string(a.Level), Reasons: a.Reasons}
	job.Note(e.now(), "triage", "%s: %s", risk.Label(a.Level), strings.Join(a.Reasons, "; "))
	job.Stage = "claim"
	return nil
}

// triageRisk is the triage agent's own grading; an answer without a valid
// level counts as P0.
func triageRisk(t state.Triage) risk.Assessment {
	level := risk.Level(t.Risk)
	if !risk.Valid(level) {
		return risk.Assessment{Level: risk.High, Reasons: []string{"triage agent gave no valid risk level"}}
	}
	why := strings.TrimSpace(t.RiskReason)
	if why == "" {
		why = "no reason given"
	}
	return risk.Assessment{Level: level, Reasons: []string{"triage agent: " + why}}
}

// assessDiff raises the job's risk from the diff the branch would submit.
// The level only goes up: a branch that turned out smaller than planned
// keeps the level triage gave it. Before the submit gate the base may not
// be fetched yet (the profile's default branch changed meanwhile), so a
// diff that cannot be read keeps the current level there (strict false);
// submit grades the merged branch strictly before it pushes.
func (e *Engine) assessDiff(ctx context.Context, jc *jobCtx, strict bool) error {
	job := jc.job
	if err := e.requireWorktree(ctx, jc); err != nil {
		return err
	}
	head, err := jc.gh.HeadSHA(ctx, job.Worktree)
	if err != nil {
		return err
	}
	// Graded every time, not cached by HEAD: the profile's rules and the
	// base may have changed while the job waited.
	files, err := jc.gh.DiffStat(ctx, job.Worktree, "origin/"+jc.prof.DefaultBranch)
	if err != nil {
		if !strict {
			return nil
		}
		return err
	}
	d := risk.Diff(files, jc.prof.RiskRules())
	prev := risk.Level("")
	if job.Risk == nil {
		job.Risk = &state.Risk{}
	} else {
		prev = risk.Level(job.Risk.Level)
	}
	level := risk.Max(prev, d.Level)
	if level != prev || d.Level == level {
		job.Risk.Reasons = appendNew(job.Risk.Reasons, d.Reasons...)
	}
	job.Risk.Level, job.Risk.DiffSHA = string(level), head
	if level != prev {
		job.Note(e.now(), "submit", "%s from the diff: %s", risk.Label(level), strings.Join(d.Reasons, "; "))
	}
	return nil
}

// appendNew appends the items not already in list.
func appendNew(list []string, items ...string) []string {
	have := map[string]bool{}
	for _, s := range list {
		have[s] = true
	}
	for _, s := range items {
		if !have[s] {
			list = append(list, s)
			have[s] = true
		}
	}
	return list
}

func (e *Engine) claimText(jc *jobCtx) (string, error) {
	job := jc.job
	vars := profiles.ClaimVars{Summary: job.Title, Machine: e.Machine, Branch: job.Branch, Issue: job.Issue, Agent: candidateName(job, "implement")}
	if job.Triage != nil {
		vars.Plan, vars.ETA = job.Triage.Plan, job.Triage.ETA
	}
	return jc.prof.RenderClaim(vars)
}

func candidateName(job *state.Job, role string) string {
	if e, ok := job.Executions[role]; ok {
		return e.String()
	}
	return "agent"
}

func (e *Engine) claim(ctx context.Context, jc *jobCtx) error {
	job := jc.job
	if jc.prof.Claim.Mode == profiles.ClaimNone {
		job.Stage = "worktree"
		return nil
	}
	recheck := job.Intent("claim") == nil
	if in := job.Intent("claim"); in != nil && in.State == state.IntentPending {
		// An earlier attempt may or may not have posted the claim: re-check
		// only if it is not on the issue.
		_, found, err := e.findMarked(ctx, jc, "claim", job.Issue)
		if err != nil {
			return err
		}
		recheck = !found
	}
	if recheck {
		// Right before posting: nobody else claimed it or opened a PR, and we
		// are under the per-repo claim limit.
		_, excluded, err := e.filters(ctx, jc)
		if err != nil {
			return err
		}
		if len(excluded) > 0 {
			return discard("before claiming: %s", strings.Join(excluded, "; "))
		}
		if limit := e.Cfg.Config.Limits.ActiveClaimsPerRepo; limit > 0 {
			unlock, err := e.Store.LockRepo(job.Repo)
			if err != nil {
				return wait("another process is claiming in %s: %v", job.Repo, err)
			}
			// Held until the claim is posted (or fails), so a concurrent job
			// cannot take the same slot.
			defer unlock()
			jobs, errs := e.Store.List()
			if len(errs) > 0 {
				return block("cannot check activeClaimsPerRepo: %v", errs[0])
			}
			if n := state.ActiveClaims(jobs, job.Repo, job.ID); n >= limit {
				return wait("activeClaimsPerRepo reached (%d/%d) for %s", n, limit, job.Repo)
			}
		}
	}
	// The text approved at the gate (possibly edited) is what is posted.
	text := ""
	if g := job.Gate; g != nil && g.Stage == "claim" && g.Kind == state.GateIssueComment {
		text = g.Body
	} else if job.ClaimText != "" && job.Intent("claim") != nil {
		// A retry posts what the earlier attempt recorded.
		text = job.ClaimText
	} else {
		rendered, err := e.claimText(jc)
		if err != nil {
			return block("render claim: %v", err)
		}
		text = rendered
	}
	job.ClaimText = text
	url, err := e.comment(ctx, jc, "claim", job.Issue, text, false)
	if err != nil {
		return err
	}
	if job.Claim == nil {
		job.Claim = &state.ClaimState{}
	}
	job.Claim.URL = url
	if job.Claim.PostedAt.IsZero() {
		job.Claim.PostedAt = e.now()
	}
	job.Stage = "worktree"
	return nil
}

// maintainClaim renews a live claim before it goes stale, until the PR is
// open.
func (e *Engine) maintainClaim(ctx context.Context, jc *jobCtx) error {
	job, hours := jc.job, jc.prof.Claim.RenewHours
	if hours <= 0 || !job.HoldsClaim() || job.PR != 0 || jc.prof.Claim.Mode == profiles.ClaimNone {
		return nil
	}
	last := job.Claim.PostedAt
	if job.Claim.RenewedAt.After(last) {
		last = job.Claim.RenewedAt
	}
	if e.now().Sub(last) < time.Duration(hours)*time.Hour {
		return nil
	}
	// Renew only a claim that is still ours: someone may have taken over
	// while nothing ran, or the claim may have been released by hand.
	if _, excluded, err := e.filters(ctx, jc); err != nil {
		return err
	} else if len(excluded) > 0 {
		return block("not renewing the claim: %s", strings.Join(excluded, "; "))
	}
	if _, found, err := e.findMarked(ctx, jc, "claim", job.Issue); err != nil {
		return err
	} else if !found {
		return block("our claim comment is no longer on the issue; not renewing it")
	}
	n := job.Claim.Renewals + 1
	body := fmt.Sprintf("Update: still working on this (stage: %s).", job.Stage)
	if _, err := e.comment(ctx, jc, fmt.Sprintf("renew-%d", n), job.Issue, body, false); err != nil {
		return err
	}
	job.Claim.Renewals, job.Claim.RenewedAt = n, e.now()
	return e.save(job)
}

func (e *Engine) worktree(ctx context.Context, jc *jobCtx) error {
	job, prof := jc.job, jc.prof
	if err := e.ensureCheckout(ctx, jc); err != nil {
		return err
	}
	if fileExists(job.Worktree) {
		if err := e.checkWorktree(ctx, jc); err != nil {
			return err
		}
		if dirty, err := jc.gh.Dirty(ctx, job.Worktree); err != nil || dirty {
			return block("%s has uncommitted changes; not taking it over", job.Worktree)
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(job.Worktree), 0o755); err != nil {
			return err
		}
		if sha, _ := jc.gh.RevParse(ctx, jc.checkout, "refs/heads/"+job.Branch); sha != "" {
			if !job.BranchCreated {
				return block("branch %s already exists in %s and was not created by this job; rename or delete it, then re-run", job.Branch, jc.checkout)
			}
			if err := jc.gh.WorktreeAddExisting(ctx, jc.checkout, job.Worktree, job.Branch); err != nil {
				return err
			}
		} else {
			if err := jc.gh.WorktreeAdd(ctx, jc.checkout, job.Worktree, job.Branch, "origin/"+prof.DefaultBranch); err != nil {
				return err
			}
			job.BranchCreated = true
		}
	}
	job.Stage = "implement"
	return nil
}

type implementAnswer struct {
	Summary             string `json:"summary"`
	CommitMessage       string `json:"commitMessage"`
	PRTitle             string `json:"prTitle"`
	FailingTest         string `json:"failingTest"`
	TestFailedBeforeFix bool   `json:"testFailedBeforeFix"`
	Notes               string `json:"notes"`
}

// maxVerifyAttempts bounds implement passes that only fix verify failures.
const maxVerifyAttempts = 2

// change runs the implement agent with ctxt, verifies, and commits. It is
// shared by implement, conflict resolution, CI fixes and review comments.
func (e *Engine) change(ctx context.Context, jc *jobCtx, ctxt prompts.ImplementContext, fallbackMsg string) (implementAnswer, error) {
	job := jc.job
	var ans implementAnswer
	var paths []string
	for attempt := 1; ; attempt++ {
		prompt := prompts.Implement(e.issueFor(ctx, jc), jc.promptProfile(), ctxt)
		used, err := e.agent(ctx, jc, "implement", agents.Task{Dir: job.Worktree, Prompt: prompt, Schema: prompts.ImplementSchema, Write: true}, &ans)
		if err != nil {
			return ans, err
		}
		job.Implementer = &used
		changed, _, err := jc.gh.Status(ctx, job.Worktree)
		if err != nil {
			return ans, err
		}
		// The agent's changes: everything changed except earlier verify
		// output (recorded by verify).
		artifacts := map[string]bool{}
		for _, a := range job.Artifacts {
			artifacts[a] = true
		}
		paths = paths[:0]
		for _, p := range changed {
			if !artifacts[p] {
				paths = append(paths, p)
			}
		}
		out, err := e.verify(ctx, jc)
		if err == nil {
			break
		}
		var b blockError
		if errors.As(err, &b) {
			return ans, err // not a test failure the agent could fix
		}
		if attempt >= maxVerifyAttempts {
			return ans, block("verify still fails after %d implement attempts: %v", attempt, err)
		}
		ctxt.VerifyFailure = out
	}
	// The agent only edits files; the pipeline checks that conflict markers
	// are gone, then stages everything (which marks the paths resolved) and
	// concludes the merge with the commit below.
	for _, f := range ctxt.Conflicts {
		if hasConflictMarkers(filepath.Join(job.Worktree, f)) {
			return ans, block("conflict markers remain in %s", f)
		}
	}
	msg := strings.TrimSpace(ans.CommitMessage)
	if msg == "" {
		msg = fallbackMsg
	}
	merging, _ := jc.gh.RevParse(ctx, job.Worktree, "MERGE_HEAD")
	if len(paths) > 0 || merging != "" {
		if err := jc.gh.Commit(ctx, job.Worktree, msg+"\n", paths); err != nil {
			return ans, err
		}
	}
	if head, err := jc.gh.HeadSHA(ctx, job.Worktree); err == nil {
		job.VerifiedSHA = head
	}
	return ans, nil
}

func (e *Engine) implement(ctx context.Context, jc *jobCtx) error {
	job := jc.job
	ctxt := prompts.ImplementContext{}
	if job.Triage != nil {
		ctxt.Triage = job.Triage.Plan + " Location: " + strings.Join(job.Triage.Location, ", ")
	}
	for _, f := range job.Findings {
		ctxt.Findings = append(ctxt.Findings, fmt.Sprintf("[%s] %s (%s:%d) %s", f.Severity, f.Title, f.File, f.Line, f.Detail))
	}
	ans, err := e.change(ctx, jc, ctxt, fmt.Sprintf("fix: address #%d", job.Issue))
	if err != nil {
		return err
	}
	ahead, err := jc.gh.CommitsAhead(ctx, job.Worktree, "origin/"+jc.prof.DefaultBranch)
	if err != nil {
		return err
	}
	if strings.TrimSpace(ahead) == "" {
		return block("the implement agent made no change")
	}
	if len(job.Findings) == 0 && !ans.TestFailedBeforeFix {
		job.Note(e.now(), "implement", "agent did not confirm a failing test before the fix")
	}
	job.Summary = ans.Summary
	if ans.CommitMessage != "" && job.CommitMsg == "" {
		job.CommitMsg = ans.CommitMessage
	}
	if ans.PRTitle != "" {
		job.PRTitle = ans.PRTitle
	}
	job.Findings = nil
	job.Stage = "review"
	return nil
}

// verify runs the profile's verify commands in the worktree. They come from
// the user's config, never from issue or comment text.
func (e *Engine) verify(ctx context.Context, jc *jobCtx) (string, error) {
	job := jc.job
	timeout := e.VerifyTimeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	noauth, err := os.MkdirTemp("", "gh-assistant-noauth-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(noauth)
	// Untracked files that appear while verify runs are its output: record
	// them so they are never committed and never mistaken for someone
	// else's files.
	_, before, err := jc.gh.Status(ctx, job.Worktree)
	if err != nil {
		return "", err
	}
	// Tracked content must be the same after verify: a command that
	// regenerates or formats files would otherwise pass on content that is
	// not what gets committed and pushed.
	contentBefore, err := e.snapshotContent(ctx, jc)
	if err != nil {
		return "", err
	}
	changedContent := func() error {
		after, err := e.snapshotContent(ctx, jc)
		if err != nil {
			return err
		}
		if after.changedSince(contentBefore) {
			return block("the verify commands modified files that will be committed; make them check-only (for example a formatter's --check mode)")
		}
		return nil
	}
	defer func() {
		_, after, err := jc.gh.Status(ctx, job.Worktree)
		if err != nil {
			return
		}
		had := map[string]bool{}
		for _, f := range before {
			had[f] = true
		}
		for _, f := range job.Artifacts {
			had[f] = true
		}
		for _, f := range after {
			if !had[f] {
				job.Artifacts = append(job.Artifacts, f)
			}
		}
	}()
	for i, cmdline := range jc.prof.Verify {
		vctx, cancel := context.WithTimeout(ctx, timeout)
		cmd := exec.CommandContext(vctx, "sh", "-c", cmdline)
		cmd.Dir = job.Worktree
		cmd.WaitDelay = 5 * time.Second
		agents.KillGroupOnCancel(cmd)
		// Repository scripts are third-party code: run them without GitHub
		// credentials.
		cmd.Env = agents.SafeEnv(noauth)
		log := filepath.Join(e.logDir(job), fmt.Sprintf("%s-verify-%d.log", e.now().Format("20060102T150405"), i+1))
		tail := &tailBuffer{max: 8000}
		var sink io.Writer = tail
		if mkErr := os.MkdirAll(filepath.Dir(log), 0o700); mkErr == nil {
			if f, ferr := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); ferr == nil {
				fmt.Fprintf(f, "$ %s\n", cmdline)
				defer f.Close()
				sink = io.MultiWriter(f, tail)
			}
		}
		cmd.Stdout, cmd.Stderr = sink, sink
		err := cmd.Run()
		cancel()
		if err != nil {
			if cerr := changedContent(); cerr != nil {
				return "", cerr
			}
			return "$ " + cmdline + "\n" + tail.String(), fmt.Errorf("%q failed: %v (log %s)", cmdline, err, log)
		}
	}
	if err := changedContent(); err != nil {
		return "", err
	}
	return "", nil
}

// contentSnapshot records what a commit would contain: the diff of tracked
// files and a hash of every untracked file that is not verify output (the
// agent's new files).
type contentSnapshot struct {
	diff  string
	files map[string]string
}

func (e *Engine) snapshotContent(ctx context.Context, jc *jobCtx) (contentSnapshot, error) {
	snap := contentSnapshot{files: map[string]string{}}
	diff, err := jc.gh.TrackedDiff(ctx, jc.job.Worktree)
	if err != nil {
		return snap, err
	}
	snap.diff = diff
	_, untracked, err := jc.gh.Status(ctx, jc.job.Worktree)
	if err != nil {
		return snap, err
	}
	artifact := map[string]bool{}
	for _, a := range jc.job.Artifacts {
		artifact[a] = true
	}
	for _, u := range untracked {
		if artifact[u] {
			continue
		}
		h := sha256.New()
		f, err := os.Open(filepath.Join(jc.job.Worktree, u))
		if err != nil {
			return snap, fmt.Errorf("fingerprint %s: %w", u, err)
		}
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return snap, fmt.Errorf("fingerprint %s: %w", u, err)
		}
		snap.files[u] = hex.EncodeToString(h.Sum(nil))
	}
	return snap, nil
}

// changedSince reports whether content that existed in before was modified
// or removed. Files that appeared since are verify output, not changes.
func (after contentSnapshot) changedSince(before contentSnapshot) bool {
	if after.diff != before.diff {
		return true
	}
	for path, hash := range before.files {
		if after.files[path] != hash {
			return true
		}
	}
	return false
}

type reviewAnswer struct {
	Findings []state.Finding `json:"findings"`
}

func actionable(f state.Finding) bool {
	return f.Severity == "P0" || f.Severity == "P1" || f.Severity == "P2"
}

func (e *Engine) review(ctx context.Context, jc *jobCtx) error {
	job, prof := jc.job, jc.prof
	base := "origin/" + prof.DefaultBranch
	findings, reviewed, err := e.runReview(ctx, jc, base)
	if err != nil {
		return err
	}
	var real []state.Finding
	for _, f := range findings {
		if actionable(f) {
			real = append(real, f)
		}
	}
	if len(real) == 0 {
		job.ReviewedSHA = reviewed
		job.Findings = nil
		job.Note(e.now(), "review", "clean (%d non-blocking notes)", len(findings))
		job.Stage = "submit"
		return nil
	}
	job.Rounds++
	job.Findings = real
	limit := e.Cfg.Config.Limits.ReviewRounds
	if limit > 0 && job.Rounds > limit {
		return block("review still reports %d problems after %d rounds (limit %d); a human should look", len(real), job.Rounds-1, limit)
	}
	job.Note(e.now(), "review", "round %d: %d findings, back to implement", job.Rounds, len(real))
	job.Stage = "implement"
	return nil
}

// runReview reviews HEAD and returns the findings with the sha that was
// reviewed. HEAD is pinned before the reviewer starts; if it moves during the
// review the result is discarded.
func (e *Engine) runReview(ctx context.Context, jc *jobCtx, base string) ([]state.Finding, string, error) {
	before, err := jc.gh.HeadSHA(ctx, jc.job.Worktree)
	if err != nil {
		return nil, "", err
	}
	findings, err := e.reviewOnce(ctx, jc, base)
	if err != nil {
		return nil, "", err
	}
	after, err := jc.gh.HeadSHA(ctx, jc.job.Worktree)
	if err != nil {
		return nil, "", err
	}
	if after != before {
		return nil, "", fmt.Errorf("HEAD moved during the review (%s -> %s); reviewing again next run", short(before), short(after))
	}
	return findings, before, nil
}

// reviewOnce uses `codex review --base` for codex reviewers and a structured
// review prompt for others, falling back through the pool.
func (e *Engine) reviewOnce(ctx context.Context, jc *jobCtx, base string) ([]state.Finding, error) {
	job := jc.job
	var lastErr error
	for _, ex := range candidates(job, "review") {
		if err := e.checkBudget(job, agents.Usage{}); err != nil {
			return nil, err
		}
		if ex.Provider == "codex" {
			found, a, err := e.Agents.CodexReview(ctx, ex, job.Worktree, base, e.AgentTimeout)
			job.Attempts = append(job.Attempts, state.Attempt{Role: "review", Agent: a.Agent, At: e.now(), OK: err == nil, Error: errString(err), LogRef: a.Log, Usage: a.Usage, Session: a.Session})
			if berr := e.checkBudget(job, agents.Usage{}); berr != nil {
				return nil, berr
			}
			if err != nil {
				lastErr = err
				continue
			}
			if len(found) > 0 {
				out := make([]state.Finding, 0, len(found))
				for _, f := range found {
					out = append(out, state.Finding{Severity: f.Severity, Title: f.Title, File: f.File, Line: f.Line, Detail: f.Detail})
				}
				return out, nil
			}
			// No findings in free text: confirm with a structured review by
			// the same model before calling the change clean.
			job2 := *job
			job2.Executions = map[string]agents.Execution{"review": ex}
			job2.Fallbacks = nil
			var ans reviewAnswer
			sub := &jobCtx{job: &job2, prof: jc.prof, gh: jc.gh, w: jc.w, checkout: jc.checkout, issue: jc.issue}
			prompt := prompts.ReviewInRepo(e.issueFor(ctx, jc), jc.promptProfile(), base)
			if _, err := e.agent(ctx, sub, "review", agents.Task{Dir: job.Worktree, Prompt: prompt, Schema: prompts.ReviewSchema}, &ans); err != nil {
				job.Attempts = job2.Attempts
				lastErr = err
				continue
			}
			job.Attempts = job2.Attempts
			return ans.Findings, nil
		}
		diff, err := jc.gh.Diff(ctx, job.Worktree, base)
		if err != nil {
			return nil, err
		}
		if len(diff) > prompts.MaxReviewDiff {
			lastErr = fmt.Errorf("%s: the diff (%d bytes) is too large to review in a prompt", ex, len(diff))
			continue
		}
		job2 := *job
		job2.Executions = map[string]agents.Execution{"review": ex}
		job2.Fallbacks = nil
		var ans reviewAnswer
		sub := &jobCtx{job: &job2, prof: jc.prof, gh: jc.gh, w: jc.w, checkout: jc.checkout, issue: jc.issue}
		if _, err := e.agent(ctx, sub, "review", agents.Task{Dir: job.Worktree, Prompt: prompts.Review(e.issueFor(ctx, jc), jc.promptProfile(), diff), Schema: prompts.ReviewSchema}, &ans); err != nil {
			job.Attempts = job2.Attempts
			lastErr = err
			continue
		}
		job.Attempts = job2.Attempts
		return ans.Findings, nil
	}
	if lastErr == nil {
		return nil, block("no available agent for role review")
	}
	var b blockError
	if errors.As(lastErr, &b) || isBudget(lastErr) {
		return nil, lastErr
	}
	return nil, block("review: every agent failed (last: %v)", lastErr)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

var fixesRe = regexp.MustCompile(`(?i)\b(fix(es|ed)?|close[sd]?|resolve[sd]?)\s+#(\d+)\b`)

type prAnswer struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// updateBranch merges (or, if the profile says so, rebases onto) the latest
// upstream default branch. Conflicts are resolved by the implement agent;
// resolved reports that, so the caller can have the result reviewed.
func (e *Engine) updateBranch(ctx context.Context, jc *jobCtx) (resolved bool, err error) {
	job, prof := jc.job, jc.prof
	if err := e.checkOrigin(ctx, jc); err != nil {
		return false, err
	}
	if err := jc.gh.Fetch(ctx, job.Worktree, "origin", prof.DefaultBranch); err != nil {
		return false, err
	}
	base := "origin/" + prof.DefaultBranch
	if prof.Update == "rebase" && prof.ForcePush {
		if err := jc.gh.Rebase(ctx, job.Worktree, base); err != nil {
			return false, block("rebase onto %s failed; resolve it by hand: %v", base, err)
		}
		return false, nil
	}
	err = jc.gh.Merge(ctx, job.Worktree, base)
	if errors.Is(err, ghx.ErrConflict) {
		files, _ := jc.gh.ConflictFiles(ctx, job.Worktree)
		_, err = e.change(ctx, jc, prompts.ImplementContext{Conflicts: files}, "Merge "+base)
		return err == nil, err
	}
	return false, err
}

func (e *Engine) submit(ctx context.Context, jc *jobCtx) error {
	job, prof := jc.job, jc.prof
	head, err := jc.gh.HeadSHA(ctx, job.Worktree)
	if err != nil {
		return err
	}
	if head != job.ReviewedSHA {
		job.Note(e.now(), "submit", "HEAD %s is not the reviewed commit %s; reviewing again", short(head), short(job.ReviewedSHA))
		job.Stage = "review"
		return nil
	}
	if job.PR == 0 {
		resolved, err := e.updateBranch(ctx, jc)
		if err != nil {
			return err
		}
		if resolved {
			job.Note(e.now(), "submit", "merge conflicts were resolved by an agent; reviewing again")
			job.Stage = "review"
			return nil
		}
		merged, err := jc.gh.HeadSHA(ctx, job.Worktree)
		if err != nil {
			return err
		}
		// Either nothing to merge, or a merge whose first parent is the
		// reviewed commit; anything else (a commit made meanwhile) is
		// reviewed again.
		if merged != job.ReviewedSHA {
			if first, _ := jc.gh.RevParse(ctx, job.Worktree, "HEAD^1"); first != job.ReviewedSHA {
				job.Stage = "review"
				job.Note(e.now(), "submit", "HEAD %s is not a merge of the reviewed commit; reviewing again", short(merged))
				return nil
			}
		}
		if out, err := e.verify(ctx, jc); err != nil {
			return block("verify fails after merging %s: %v\n%s", prof.DefaultBranch, err, out)
		}
		if after, err := jc.gh.HeadSHA(ctx, job.Worktree); err != nil {
			return err
		} else if after != merged {
			job.Stage = "review"
			job.Note(e.now(), "submit", "HEAD moved during verify (%s -> %s); reviewing again", short(merged), short(after))
			return nil
		}
		// A clean merge of the base branch does not change what was reviewed.
		job.ReviewedSHA, job.VerifiedSHA = merged, merged
		// But it can change what is submitted (a file renamed upstream into a
		// high-risk path): grade the merged branch before it leaves.
		if err := e.assessDiff(ctx, jc, true); err != nil {
			return err
		}
		// Asked again when the level rose and submit needs a person at all: by
		// the risk checkpoint or by the user's own submit gate.
		if level := jobRisk(job); gateRisk(job, "submit") != jc.riskLineAtGate &&
			(e.Cfg.RiskConfirm(level, config.CheckpointSubmit) || e.Cfg.GateFor("submit") == config.GateConfirm) {
			job.Note(e.now(), "submit", "%s after merging %s; asking again before pushing", risk.Label(level), prof.DefaultBranch)
			return errRiskRose
		}
	}
	if err := e.ensureForkRemote(ctx, jc); err != nil {
		return err
	}
	if err := e.push(ctx, jc); err != nil {
		return err
	}
	if err := e.openPR(ctx, jc); err != nil {
		return err
	}
	if len(prof.Labels.Needs) > 0 && !prof.Labels.CanAdd {
		body := fmt.Sprintf("Could a maintainer add the label(s) %s? I don't have permission to add labels.", quoteList(prof.Labels.Needs))
		if _, err := e.comment(ctx, jc, "label-request", job.PR, body, true); err != nil {
			return err
		}
	}
	job.Stage = "babysit"
	return nil
}

func quoteList(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = "`" + strings.ReplaceAll(s, "`", "") + "`"
	}
	return strings.Join(q, ", ")
}

// ensureForkRemote makes sure the worktree has the fork remote. A missing
// fork is never created here: that needs `gh repo fork`, which the user runs.
func (e *Engine) ensureForkRemote(ctx context.Context, jc *jobCtx) error {
	job, prof := jc.job, jc.prof
	url := prof.ForkURL(e.Identity.Login)
	if url != "" && (sameRemote(url, "https://github.com/"+prof.Upstream) || sameRemote(url, e.upstreamURL(prof.Upstream))) {
		return block("the configured fork %s is the upstream itself; set profile.fork to your fork", url)
	}
	if fetchURL, err := jc.gh.RemoteURL(ctx, job.Worktree, prof.ForkRemote); err == nil {
		pushURLs, err := jc.gh.RemotePushURLs(ctx, job.Worktree, prof.ForkRemote)
		if err != nil {
			return err
		}
		ok := url != "" && sameRemote(fetchURL, url) && len(pushURLs) > 0
		for _, p := range pushURLs {
			ok = ok && sameRemote(p, url)
		}
		if !ok {
			return block("remote %q points at %s (push %s), not the configured fork %s; fix the remote or profile.fork", prof.ForkRemote, fetchURL, strings.Join(pushURLs, ", "), url)
		}
		if err := e.checkForkParent(ctx, jc); err != nil {
			return err
		}
		return e.setForkOwner(jc)
	}
	if url == "" {
		return block("no fork URL: set profile.fork or let gh-assistant read your GitHub login")
	}
	if err := e.checkForkParent(ctx, jc); err != nil {
		return err
	}
	if err := jc.gh.AddRemote(ctx, job.Worktree, prof.ForkRemote, url); err != nil {
		return err
	}
	// URL rewriting (insteadOf / pushInsteadOf) can still send pushes
	// elsewhere: check the effective URLs of the new remote too.
	return e.ensureForkRemote(ctx, jc)
}

// checkForkParent makes sure a derived fork (<login>/<name>) is a fork of
// this upstream and not an unrelated repository of the same name. A fork set
// explicitly in the profile is the user's choice and is not looked up.
func (e *Engine) checkForkParent(ctx context.Context, jc *jobCtx) error {
	prof := jc.prof
	if prof.Fork != "" {
		return nil
	}
	name := e.Identity.Login + "/" + prof.Name()
	r, err := jc.gh.GetRepo(ctx, name)
	if err != nil && !errors.Is(err, ghx.ErrNotFound) {
		return fmt.Errorf("check fork %s: %w", name, err) // transient: retried next run
	}
	if err != nil || !r.Fork {
		return block("no fork %s found; create it with `gh repo fork %s --clone=false --remote=false` and re-run", name, prof.Upstream)
	}
	if r.Parent == nil || !strings.EqualFold(r.Parent.FullName, prof.Upstream) {
		parent := "unknown"
		if r.Parent != nil {
			parent = r.Parent.FullName
		}
		return block("%s is a fork of %s, not %s; set profile.fork to your fork of %s", name, parent, prof.Upstream, prof.Upstream)
	}
	return nil
}

var ownerFromURLRe = regexp.MustCompile(`github\.com[:/]([A-Za-z0-9_.-]+)/`)

func (e *Engine) setForkOwner(jc *jobCtx) error {
	// Derived from the current profile and account on every call, and stored
	// only once it is valid, so a stale or rejected value is never reused.
	owner := e.Identity.Login
	if m := ownerFromURLRe.FindStringSubmatch(jc.prof.ForkURL(e.Identity.Login)); m != nil {
		owner = m[1]
	}
	if owner == "" {
		return block("cannot tell the fork owner; set profile.fork")
	}
	// gh pr create --head <owner>:<branch> only supports a user as owner.
	if e.Identity.Login == "" || !strings.EqualFold(owner, e.Identity.Login) {
		return block("fork owner %s is not your account %s; forks owned by organizations are not supported yet", owner, e.Identity.Login)
	}
	if jc.job.ForkOwner != "" && !strings.EqualFold(jc.job.ForkOwner, owner) {
		return block("this job pushed to %s's fork but the profile now points at %s's; restore the profile or abandon the job", jc.job.ForkOwner, owner)
	}
	jc.job.ForkOwner = owner
	return nil
}

func (e *Engine) openPR(ctx context.Context, jc *jobCtx) error {
	job, prof := jc.job, jc.prof
	if job.PR != 0 {
		return nil
	}
	head := job.ForkOwner + ":" + job.Branch
	var title, body string
	if g := job.Gate; g != nil && g.Stage == "submit" && g.Kind == state.GatePRCreate {
		// The text approved at the gate (possibly edited).
		title, body = g.Title, g.Body
	} else if in := job.Intent("pr-create"); in == nil || in.State != state.IntentDone {
		var err error
		if title, body, err = e.prText(ctx, jc); err != nil {
			return err
		}
	}
	receipt, err := e.write(ctx, job, writeOp{
		id: "pr-create", kind: "pr-create", target: job.Upstream + " " + head,
		readback: func(ctx context.Context) (string, bool, error) {
			prs, err := jc.gh.FindPRs(ctx, job.Upstream, job.ForkOwner, job.Branch)
			if err != nil {
				return "", false, err
			}
			// Our PR carries the job's marker, whatever its state now (a
			// maintainer may have closed it before we recorded it). Without
			// the marker, only an open PR against the default branch counts:
			// a closed PR that once used the same branch is history.
			mark := marker(job.ID, "pr-create")
			for _, pr := range prs {
				if strings.Contains(pr.Body, mark) {
					return fmt.Sprintf("%d %s", pr.Number, pr.URL), true, nil
				}
			}
			for _, pr := range prs {
				if pr.State == "OPEN" && pr.BaseRefName == prof.DefaultBranch {
					return fmt.Sprintf("%d %s", pr.Number, pr.URL), true, nil
				}
			}
			return "", false, nil
		},
		perform: func(ctx context.Context) (string, error) {
			full := strings.TrimRight(body, "\n") + "\n\n" + marker(job.ID, "pr-create") + "\n"
			return jc.w.CreatePR(ctx, job.Upstream, prof.DefaultBranch, head, title, full, false)
		},
	})
	if err != nil {
		return err
	}
	var num int
	var url string
	if _, err := fmt.Sscanf(receipt, "%d %s", &num, &url); err != nil || num == 0 {
		return block("could not parse PR receipt %q", receipt)
	}
	job.PR, job.PRURL = num, url
	return nil
}

// prText fills the PR template with the reply agent; a plain body is the
// fallback. The body always links the issue.
func (e *Engine) prText(ctx context.Context, jc *jobCtx) (string, string, error) {
	job, prof := jc.job, jc.prof
	title := job.PRTitle
	if title == "" {
		title = strings.SplitN(job.CommitMsg, "\n", 2)[0]
	}
	if title == "" {
		title = job.Title
	}
	tmpl := ""
	if prof.PRTemplate != "" {
		if b, err := readInside(job.Worktree, prof.PRTemplate, 64*1024); err == nil {
			tmpl = string(b)
		} else {
			job.Note(e.now(), "submit", "PR template not used: %v", err)
		}
	}
	stat, _ := jc.gh.CommitsAhead(ctx, job.Worktree, "origin/"+prof.DefaultBranch)
	body := job.Summary
	var ans prAnswer
	if _, err := e.agent(ctx, jc, "reply", agents.Task{Dir: job.Worktree, Prompt: prompts.PRBody(e.issueFor(ctx, jc), jc.promptProfile(), tmpl, job.Summary, stat), Schema: prompts.PRBodySchema}, &ans); err == nil {
		if strings.TrimSpace(ans.Title) != "" {
			title = strings.TrimSpace(ans.Title)
		}
		if strings.TrimSpace(ans.Body) != "" {
			body = ans.Body
		}
	} else if isBudget(err) || ctx.Err() != nil {
		// A spent budget stops the job; it is not a reason to post a plain
		// body instead.
		return "", "", err
	} else {
		job.Note(e.now(), "submit", "reply agent failed, using a plain PR body: %v", err)
	}
	if m := fixesRe.FindAllStringSubmatch(body, -1); !hasIssueRef(m, job.Issue) {
		body = strings.TrimRight(body, "\n") + fmt.Sprintf("\n\nFixes #%d\n", job.Issue)
	}
	if len(title) > 200 {
		title = title[:200]
	}
	return strings.TrimSpace(strings.ReplaceAll(title, "\n", " ")), body, nil
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.buf) }

// readInside reads root/rel after resolving symlinks, refusing anything that
// resolves outside root, and reads at most max bytes.
func readInside(root, rel string, max int64) ([]byte, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(filepath.Join(root, rel))
	if err != nil {
		return nil, err
	}
	if r, err := filepath.Rel(realRoot, real); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
		return nil, fmt.Errorf("%s resolves outside the worktree", rel)
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max))
}

func hasConflictMarkers(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "<<<<<<< ") || strings.HasPrefix(line, ">>>>>>> ") || line == "=======" {
			return true
		}
	}
	return false
}

// checkWorktree makes sure an existing directory is this job's worktree: a
// worktree of the checkout, rooted at the path, on the job's branch.
func (e *Engine) checkWorktree(ctx context.Context, jc *jobCtx) error {
	job := jc.job
	top, branch, common, err := jc.gh.WorktreeInfo(ctx, job.Worktree)
	if err != nil {
		return block("%s exists but is not a git worktree: %v", job.Worktree, err)
	}
	_, _, checkoutCommon, err := jc.gh.WorktreeInfo(ctx, jc.checkout)
	if err != nil {
		return err
	}
	if !samePath(top, job.Worktree) || !samePath(common, checkoutCommon) || branch != job.Branch {
		return block("%s is not this job's worktree (top %s, branch %s); move it away or remove it", job.Worktree, top, branch)
	}
	return nil
}

func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

// sameRemote compares git URLs ignoring scheme, case and a trailing ".git".
func sameRemote(a, b string) bool {
	norm := func(u string) string {
		u = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(u), "/"), ".git")
		if strings.Contains(u, "github.com") {
			u = strings.ToLower(u)
			u = strings.TrimPrefix(u, "https://")
			u = strings.TrimPrefix(u, "ssh://")
			u = strings.TrimPrefix(u, "git@")
			u = strings.Replace(u, ":", "/", 1)
		}
		return u
	}
	return norm(a) == norm(b)
}

func hasIssueRef(matches [][]string, issue int) bool {
	for _, m := range matches {
		if m[3] == fmt.Sprint(issue) {
			return true
		}
	}
	return false
}

func (e *Engine) done(ctx context.Context, jc *jobCtx) error {
	job := jc.job
	if job.Worktree != "" && fileExists(job.Worktree) {
		if err := e.checkWorktree(ctx, jc); err != nil {
			job.Note(e.now(), "done", "left %s alone: %v", job.Worktree, err)
		} else if dirty, err := jc.gh.Dirty(ctx, job.Worktree); err == nil && !dirty {
			if err := jc.gh.WorktreeRemove(ctx, jc.checkout, job.Worktree); err != nil {
				job.Note(e.now(), "done", "could not remove worktree: %v", err)
			}
		} else {
			job.Note(e.now(), "done", "kept worktree %s: uncommitted changes", job.Worktree)
		}
	}
	if job.Outcome == "" {
		job.Outcome = "done"
	}
	job.Status = state.StatusDone
	return nil
}
