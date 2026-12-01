// Package pipeline drives a job through its stages: triage, claim,
// worktree, implement, review, submit, babysit and done. Every stage is
// resumable from the job file, every stage has a human gate, and every
// GitHub write goes through githubWriter with an intent record and a
// read-back (see write.go).
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/prompts"
	"github.com/yintamaa/gh-assistant/internal/risk"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// Identity is who commits and comments are attributed to.
type Identity struct {
	Login string
	Name  string
	Email string
}

// Engine runs jobs.
type Engine struct {
	Cfg      *config.Loaded
	Store    state.Store
	Runner   ghx.Runner // nil runs real processes
	Agents   *agents.Runner
	Identity Identity
	Machine  string
	// Confirm answers a confirm gate. Nil means "not approved".
	Confirm func(job *state.Job, stage, summary string) bool
	// Until stops after this stage completes ("" runs to the end).
	Until string
	Out   io.Writer
	Now   func() time.Time
	// AllowWrites enables GitHub writes. Without it the writer refuses
	// every call, whatever the gates say.
	AllowWrites bool
	// UpstreamURL maps "owner/name" to the URL the checkout's origin must
	// fetch from; nil means https://github.com/<owner>/<name>. Tests point it
	// at local repositories.
	UpstreamURL func(upstream string) string
	// ReadbackDelay is the pause between read-back attempts.
	ReadbackDelay time.Duration
	// Timeouts for agent calls and verify commands.
	AgentTimeout  time.Duration
	VerifyTimeout time.Duration

	// approving and approvingToken name the gate Approve was asked to
	// approve: the run does nothing unless the job, freshly loaded under its
	// lock, is still waiting at exactly that gate, and that stage is still
	// behind a confirm gate when the run reaches it.
	approving      string
	approvingToken string
	// scheduled marks a run started by watch from its own list of jobs: a
	// job that was stopped for a person meanwhile (rejected in the console,
	// say) is left alone instead of being resumed.
	scheduled bool
}

// blockError stops the job for a human.
type blockError struct{ reason string }

func (e blockError) Error() string { return e.reason }

func block(format string, args ...any) error { return blockError{fmt.Sprintf(format, args...)} }

// waitError pauses the job until a later run (gate, limit).
type waitError struct{ reason string }

func (e waitError) Error() string { return e.reason }

func wait(format string, args ...any) error { return waitError{fmt.Sprintf(format, args...)} }

// discardError ends the job without doing it.
type discardError struct{ reason string }

func (e discardError) Error() string { return e.reason }

func discard(format string, args ...any) error { return discardError{fmt.Sprintf(format, args...)} }

func (e *Engine) upstreamURL(upstream string) string {
	if e.UpstreamURL != nil {
		return e.UpstreamURL(upstream)
	}
	return "https://github.com/" + upstream
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) printf(format string, args ...any) {
	if e.Out != nil {
		fmt.Fprintf(e.Out, format+"\n", args...)
	}
}

func (e *Engine) save(job *state.Job) error {
	return e.Store.Save(job, e.now())
}

// jobCtx bundles what every stage needs for one job.
type jobCtx struct {
	job  *state.Job
	prof profiles.Profile
	// gh runs reads and local git operations; it can never write to GitHub.
	gh *ghx.Client
	// w is the only GitHub writer.
	w githubWriter
	// checkout is the local clone of the upstream.
	checkout string
	// issue caches the issue title and body for prompts (third-party text).
	issue *prompts.Issue
	// riskLineAtGate is the job's risk line (level and reasons) when the
	// running stage passed its gate; a stage that finds it changed asks again
	// (errRiskRose).
	riskLineAtGate string
}

// errRiskRose: the stage found the job riskier than when it passed its gate,
// at a level that needs a person; the gate is asked again.
var errRiskRose = errors.New("risk rose since the gate")

func (e *Engine) policy(prof profiles.Profile, writes bool) ghx.Policy {
	return ghx.Policy{
		LocalGit:       true,
		GitHubWrites:   writes,
		ForkRemote:     prof.ForkRemote,
		Protected:      []string{prof.DefaultBranch},
		AllowForcePush: prof.ForcePush,
	}
}

func (e *Engine) jobContext(job *state.Job) (*jobCtx, error) {
	prof, ok := e.Cfg.Profiles[job.Repo]
	if !ok {
		return nil, fmt.Errorf("job %s: no profile %q in the config", job.ID, job.Repo)
	}
	if job.Upstream != "" && !strings.EqualFold(job.Upstream, prof.Upstream) {
		return nil, fmt.Errorf("job %s was created for %s but profile %q now points at %s; restore the profile or abandon the job", job.ID, job.Upstream, job.Repo, prof.Upstream)
	}
	gh := ghx.NewGuardedClient(e.Runner, e.policy(prof, false)).WithIdentity(e.Identity.Name, e.Identity.Email)
	jc := &jobCtx{job: job, prof: prof, gh: gh, checkout: prof.CheckoutDir(e.Cfg.Workdir())}
	if e.AllowWrites {
		jc.w = ghx.NewGuardedClient(e.Runner, e.policy(prof, true))
	} else {
		jc.w = refusingWriter{}
	}
	return jc, nil
}

func (e *Engine) logDir(job *state.Job) string {
	return filepath.Join(e.Store.Dir, "logs", job.ID)
}

// skippable stages can be turned off without stopping the pipeline.
var skippable = map[string]bool{"claim": true}

func stageIndex(stage string) int {
	for i, s := range state.Stages {
		if s == stage {
			return i
		}
	}
	return -1
}

func nextStage(stage string) string {
	for i, s := range state.Stages {
		if s == stage && i+1 < len(state.Stages) {
			return state.Stages[i+1]
		}
	}
	return "done"
}

// Run drives job from its current stage until it finishes, blocks, waits
// for a gate, reaches Until, or (in babysit) completes one pass.
func (e *Engine) Run(ctx context.Context, job *state.Job) error {
	unlock, err := e.lockFresh(job)
	if err != nil {
		return err
	}
	defer unlock()
	if e.scheduled && job.Status == state.StatusBlocked {
		return nil
	}
	if e.approving != "" {
		// Checked before anything changes: a gate rejected, approved or
		// prepared again by someone else since it was shown is left alone.
		if g := PendingGate(job); g == nil || g.Stage != e.approving || g.Token() != e.approvingToken {
			return ErrGateChanged
		}
	}
	jc, err := e.jobContext(job)
	if err != nil {
		return err
	}
	if job.Status == state.StatusBlocked || job.Status == state.StatusWaiting || job.Status == "" {
		if job.Status != "" && job.Status != state.StatusActive {
			job.Note(e.now(), job.Stage, "resumed (was %s: %s)", job.Status, job.Reason)
		}
		job.Status, job.Reason = state.StatusActive, ""
	}
	if e.Agents != nil {
		e.Agents.LogDir = e.logDir(job)
	}
	if e.Until != "" && stageIndex(job.Stage) > stageIndex(e.Until) {
		// Already past the requested stop: do nothing rather than run the
		// next stage (which may write to GitHub).
		e.printf("%s is at %s, past --until %s; nothing to do", job.ID, job.Stage, e.Until)
		return nil
	}
	for !job.Terminal() {
		stage := job.Stage
		gate := e.Cfg.GateFor(stage)
		if stage == "claim" && jc.prof.Claim.Mode == profiles.ClaimNone {
			gate = config.GateAuto // nothing will be posted
		}
		if stage == "submit" && gate != config.GateOff {
			// What would be submitted decides the risk, whatever the plan said.
			if err := e.assessDiff(ctx, jc, false); err != nil {
				return e.settle(job, stage, err)
			}
		}
		if gate == config.GateAuto {
			// A risk checkpoint only tightens: auto becomes confirm.
			if cp := e.riskCheckpoint(jc, stage); cp != "" && e.Cfg.RiskConfirm(jobRisk(job), cp) {
				gate = config.GateConfirm
			}
		}
		if e.approving != "" {
			// An approval only ever releases the gate it names. If the job
			// moved on, or the gate is no longer confirm (the config changed
			// after the text was shown), nothing runs at all.
			if stage != e.approving || gate != config.GateConfirm {
				return ErrGateChanged
			}
			e.approving = ""
		}
		if err := e.maintainClaim(ctx, jc); err != nil {
			return e.settle(job, stage, err)
		}
		switch gate {
		case config.GateOff:
			if skippable[stage] {
				job.Note(e.now(), stage, "skipped (gate off)")
				job.Stage = nextStage(stage)
				if err := e.save(job); err != nil {
					return err
				}
				if stage == e.Until {
					return nil
				}
				continue
			}
			return e.settle(job, stage, wait("stage %s is turned off in gates", stage))
		case config.GateConfirm:
			// The gate's text is prepared and saved before anyone is asked,
			// so what is approved (on a terminal, with --yes or in the
			// console) is exactly what the stage writes.
			if err := e.prepareGate(ctx, jc, stage); err != nil {
				return e.settle(job, stage, err)
			}
			if err := e.save(job); err != nil {
				return err
			}
			if !e.confirmGate(job, stage) {
				return e.settle(job, stage, wait("%s%s (re-run with --yes to approve)", confirmPrefix, stage))
			}
		}
		e.printf("%s: %s", job.ID, stage)
		jc.riskLineAtGate = gateRisk(job, stage)
		err := e.runStage(ctx, jc, stage)
		if errors.Is(err, errRiskRose) {
			// The merged branch is riskier than what the gate showed: go round
			// again, so the gate is prepared for the new level and asked anew.
			if err := e.save(job); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return e.settle(job, stage, err)
		}
		if job.Gate != nil && job.Gate.Stage == stage {
			// The stage ran: its gate text was used (or is out of date).
			job.Gate = nil
		}
		if err := e.save(job); err != nil {
			return err
		}
		if stage == e.Until || job.Stage == stage {
			return nil
		}
	}
	return nil
}

// settle records how a stage ended. Block, wait and discard are expected
// outcomes and return nil; other errors leave the job active at the same
// stage so the next run retries it.
func (e *Engine) settle(job *state.Job, stage string, err error) error {
	var b blockError
	var w waitError
	var d discardError
	switch {
	case errors.As(err, &b):
		job.Status, job.Reason = state.StatusBlocked, b.reason
	case errors.As(err, &w):
		job.Status, job.Reason = state.StatusWaiting, w.reason
	case errors.As(err, &d):
		job.Status, job.Reason = state.StatusDiscarded, d.reason
	default:
		job.Note(e.now(), stage, "error: %v", err)
		if serr := e.save(job); serr != nil {
			return errors.Join(err, serr)
		}
		return err
	}
	job.Note(e.now(), stage, "%s: %s", job.Status, job.Reason)
	e.printf("%s: %s at %s: %s", job.ID, job.Status, stage, job.Reason)
	return e.save(job)
}

// worktreeStages act on the job's worktree.
// babysit checks the worktree itself, after it knows the PR is still open;
// done never needs it.
var worktreeStages = map[string]bool{"implement": true, "review": true, "submit": true}

func (e *Engine) runStage(ctx context.Context, jc *jobCtx, stage string) error {
	if worktreeStages[stage] {
		if err := e.requireWorktree(ctx, jc); err != nil {
			return err
		}
	}
	switch stage {
	case "triage":
		return e.triage(ctx, jc)
	case "claim":
		return e.claim(ctx, jc)
	case "worktree":
		return e.worktree(ctx, jc)
	case "implement":
		return e.implement(ctx, jc)
	case "review":
		return e.review(ctx, jc)
	case "submit":
		return e.submit(ctx, jc)
	case "babysit":
		return e.babysit(ctx, jc)
	case "done":
		return e.done(ctx, jc)
	}
	return fmt.Errorf("unknown stage %q", stage)
}

// requireWorktree checks, before a stage touches the worktree, that it is
// this job's worktree and holds nothing the pipeline did not put there.
func (e *Engine) requireWorktree(ctx context.Context, jc *jobCtx) error {
	if !fileExists(jc.job.Worktree) {
		return block("worktree %s is missing", jc.job.Worktree)
	}
	// The user may have switched or reused it while the job was paused.
	if err := e.checkWorktree(ctx, jc); err != nil {
		return err
	}
	// Every pipeline change is committed before a stage ends, so changes
	// to tracked files found here are someone else's, and so are untracked
	// files other than the pipeline's own verify output.
	if dirty, err := jc.gh.DirtyTracked(ctx, jc.job.Worktree); err != nil {
		return err
	} else if dirty {
		return block("worktree %s has uncommitted changes; commit, stash or discard them, then re-run", jc.job.Worktree)
	}
	_, untracked, err := jc.gh.Status(ctx, jc.job.Worktree)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, a := range jc.job.Artifacts {
		known[a] = true
	}
	for _, u := range untracked {
		if !known[u] {
			return block("worktree %s has an untracked file %s that the pipeline did not create; move or remove it, then re-run", jc.job.Worktree, u)
		}
	}
	return nil
}

// riskCheckpoint names the risk checkpoint a stage is, or "". Start is the
// first stage that speaks for the user or writes code: the claim when one
// is posted, otherwise the worktree.
func (e *Engine) riskCheckpoint(jc *jobCtx, stage string) string {
	switch {
	case stage == "claim":
		// The claim is the start when one will be posted now.
		if jc.prof.Claim.Mode != profiles.ClaimNone && e.Cfg.GateFor("claim") != config.GateOff {
			return config.CheckpointStart
		}
	case stage == "worktree":
		// Otherwise the worktree is: decided by what this job did, not by the
		// config now, which may have changed since the claim stage passed.
		if in := jc.job.Intent("claim"); in == nil || in.State != state.IntentDone {
			return config.CheckpointStart
		}
	case stage == "submit":
		return config.CheckpointSubmit
	}
	return ""
}

// gateRisk is the risk line a gate shows: the level and its reasons.
func gateRisk(job *state.Job, stage string) string {
	if job.Risk == nil || stage == "babysit" {
		return ""
	}
	return fmt.Sprintf("%s (%s)", risk.Label(jobRisk(job)), strings.Join(job.Risk.Reasons, "; "))
}

// jobRisk is the job's assessed level; "" (not assessed) counts as P0.
func jobRisk(job *state.Job) risk.Level {
	if job.Risk == nil {
		return ""
	}
	return risk.Level(job.Risk.Level)
}

// confirmPrefix starts the reason of a job waiting at a confirm gate.
const confirmPrefix = "waiting for confirmation of "

// PendingGate returns the confirm gate job is waiting at, or nil. A job
// waiting for another reason (a claim limit, a gate turned off) has none.
func PendingGate(job *state.Job) *state.Gate {
	if job.Status != state.StatusWaiting || job.Gate == nil || job.Gate.Stage != job.Stage || !strings.HasPrefix(job.Reason, confirmPrefix) {
		return nil
	}
	return job.Gate
}

// confirmGate asks Confirm about job.Gate and records the answer on it.
func (e *Engine) confirmGate(job *state.Job, stage string) bool {
	job.Gate.Approved = false
	if e.Confirm == nil || !e.Confirm(job, stage, job.Gate.Describe()) {
		return false
	}
	if job.Gate != nil {
		job.Gate.Approved = true
	}
	return true
}

// prepareGate records what a confirm gate approves: the claim comment, the
// pull request title and body, or a description of the stage. A gate
// prepared earlier for the same stage is kept, with any edits made to it.
func (e *Engine) prepareGate(ctx context.Context, jc *jobCtx, stage string) error {
	job := jc.job
	// What the text is prepared against: where it goes and how the branch
	// gets there. A change to any of it prepares the gate again.
	context := strings.Join([]string{job.Upstream, job.Branch, jc.prof.DefaultBranch, jc.prof.ForkRemote, jc.prof.ForkURL(e.Identity.Login),
		jc.prof.Update, fmt.Sprint(jc.prof.ForcePush)}, "|")
	if g := job.Gate; g != nil && g.Stage == stage && (g.Context == context || g.Kind == state.GatePRComment) {
		// The risk shown moves with the job (level or reasons): updating it
		// changes the token, so an approval of the old text cannot release
		// it, while edits to the text are kept.
		g.Risk = gateRisk(job, stage)
		e.lockUnknownWrite(job, g)
		return nil
	}
	g := &state.Gate{Stage: stage, Kind: state.GateStage, Summary: "run stage " + stage, Context: context, PreparedAt: e.now()}
	switch stage {
	case "claim":
		var text string
		if in := job.Intent("claim"); in != nil && in.State == state.IntentPending && job.ClaimText != "" {
			// Retrying a write whose outcome is unknown: the text that was
			// attempted.
			text = job.ClaimText
		} else {
			rendered, err := e.claimText(jc)
			if err != nil {
				return block("render claim: %v", err)
			}
			text = rendered
		}
		g.Kind, g.Target, g.Body = state.GateIssueComment, fmt.Sprintf("%s#%d", job.Upstream, job.Issue), text
		g.Summary = fmt.Sprintf("post this claim comment on %s#%d:", job.Upstream, job.Issue)
	case "submit":
		g.Summary = fmt.Sprintf("merge origin/%s, re-run verify, push %s to %s and open a PR on %s",
			jc.prof.DefaultBranch, job.Branch, jc.prof.ForkRemote, job.Upstream)
		if in := job.Intent("pr-create"); job.PR == 0 && (in == nil || in.State != state.IntentDone) {
			// The reply agent writes the description in the worktree, so it
			// must be this job's worktree first.
			if err := e.requireWorktree(ctx, jc); err != nil {
				return err
			}
			if e.Agents != nil {
				e.Agents.LogDir = e.logDir(job)
			}
			g.Kind, g.Target = state.GatePRCreate, job.Upstream
			var err error
			if g.Title, g.Body, err = e.prText(ctx, jc); err != nil {
				return err
			}
			g.Summary += " with this title and description:"
		}
	case "worktree":
		g.Summary = fmt.Sprintf("start work on %s#%d: create the worktree on %s and implement the fix", job.Upstream, job.Issue, job.Branch)
	case "babysit":
		g.Summary = "check CI, conflicts and review comments on " + job.PRURL + " and act on them (may push fixes; a plain reply is shown for approval first)"
	}
	g.Risk = gateRisk(job, stage)
	e.lockUnknownWrite(job, g)
	job.Gate = g
	return nil
}

// lockUnknownWrite makes a gate's text read-only when the write it belongs
// to was attempted with an unknown outcome: the write may already be on
// GitHub, and read-back would accept it whatever the gate now says.
func (e *Engine) lockUnknownWrite(job *state.Job, g *state.Gate) {
	id := ""
	switch g.Kind {
	case state.GateIssueComment:
		id = "claim"
	case state.GatePRCreate:
		id = "pr-create"
	case state.GatePRComment:
		id = g.Intent
	}
	in := job.Intent(id)
	if id == "" || in == nil || in.State != state.IntentPending || g.Locked {
		return
	}
	g.Locked = true
	g.Summary = "finish this write; an earlier attempt's outcome is unknown, so it is read back first and posted only if missing: " + g.Summary
}

// Abandon gives up on a job: posts "Abandon:" if a claim is live, and marks
// the job abandoned. The worktree is kept.
func (e *Engine) Abandon(ctx context.Context, job *state.Job, reason string) error {
	unlock, err := e.lockFresh(job)
	if err != nil {
		return err
	}
	defer unlock()
	if job.Terminal() {
		return fmt.Errorf("%s is already %s", job.ID, job.Status)
	}
	jc, err := e.jobContext(job)
	if err != nil {
		return err
	}
	live := job.HoldsClaim()
	if !live && job.Intent("claim") != nil {
		// The claim may be on GitHub even though the job never recorded it.
		_, found, err := e.findMarked(ctx, jc, "claim", job.Issue)
		if err != nil {
			return err
		}
		live = found
	}
	if live {
		body := "Abandon: " + reason
		if _, err := e.comment(ctx, jc, "abandon", job.Issue, body, false); err != nil {
			return e.settle(job, job.Stage, err)
		}
	}
	job.Status, job.Reason, job.Outcome = state.StatusAbandoned, reason, "abandoned"
	job.Note(e.now(), job.Stage, "abandoned: %s", reason)
	return e.save(job)
}

// lockFresh takes the job's cross-process lock and reloads the job from disk,
// so a stale in-memory copy never overwrites newer state (receipts written by
// another process).
func (e *Engine) lockFresh(job *state.Job) (func(), error) {
	unlock, err := e.Store.Lock(job.ID)
	if err != nil {
		return nil, err
	}
	fresh, err := e.Store.Load(job.ID)
	switch {
	case err == nil:
		*job = fresh
	case errors.Is(err, os.ErrNotExist):
	default:
		unlock()
		return nil, err
	}
	return unlock, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
