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
}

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
		if err := e.maintainClaim(ctx, jc); err != nil {
			return e.settle(job, stage, err)
		}
		gate := e.Cfg.GateFor(stage)
		if stage == "claim" && jc.prof.Claim.Mode == profiles.ClaimNone {
			gate = config.GateAuto // nothing will be posted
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
			if e.Confirm == nil || !e.Confirm(job, stage, e.summary(jc, stage)) {
				return e.settle(job, stage, wait("waiting for confirmation of %s (re-run with --yes to approve)", stage))
			}
		}
		e.printf("%s: %s", job.ID, stage)
		err := e.runStage(ctx, jc, stage)
		if err != nil {
			return e.settle(job, stage, err)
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

// summary describes what a confirm gate is approving.
func (e *Engine) summary(jc *jobCtx, stage string) string {
	job := jc.job
	switch stage {
	case "claim":
		text, err := e.claimText(jc)
		if err != nil {
			return "post a claim comment (could not render: " + err.Error() + ")"
		}
		return fmt.Sprintf("post this claim comment on %s#%d:\n\n%s", job.Upstream, job.Issue, text)
	case "submit":
		return fmt.Sprintf("merge origin/%s, re-run verify, push %s to %s and open a PR on %s titled %q",
			jc.prof.DefaultBranch, job.Branch, jc.prof.ForkRemote, job.Upstream, job.PRTitle)
	case "babysit":
		return "check CI, conflicts and review comments on " + job.PRURL + " and act on them (may push and comment)"
	}
	return "run stage " + stage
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
