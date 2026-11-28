package pipeline

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/prompts"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// babysit runs one pass over an open PR: state, conflicts, failing checks,
// new comments. All comment and log text is untrusted: it only ever reaches
// agents as quoted data in a prompt, never a shell or an argument.
func (e *Engine) babysit(ctx context.Context, jc *jobCtx) error {
	job := jc.job
	if job.PR == 0 {
		return block("babysit without a PR number")
	}
	st, err := jc.gh.PRStatus(ctx, job.Upstream, job.PR)
	if err != nil {
		return err
	}
	if job.Babysit == nil {
		job.Babysit = &state.BabysitState{}
	}
	job.Babysit.PR = &state.PRSummary{State: st.State, Mergeable: st.Mergeable, ReviewDecision: st.ReviewDecision, CheckedAt: e.now()}
	switch st.State {
	case "MERGED":
		job.Outcome = "merged"
		job.Stage = "done"
		return nil
	case "CLOSED":
		job.Outcome = "closed without merge"
		job.Stage = "done"
		return nil
	}
	// A PR retargeted at another branch is not what the profile describes.
	if st.BaseRefName != "" && st.BaseRefName != jc.prof.DefaultBranch {
		return block("the PR now targets %s instead of %s; update the profile or handle it by hand", st.BaseRefName, jc.prof.DefaultBranch)
	}
	if g := job.Gate; g != nil && g.Stage == "babysit" && g.Kind == state.GatePRComment && g.Approved {
		// Only the reply was approved, not a whole pass: post it and stop.
		// Anything else (conflicts, checks, new comments) waits for the next
		// pass and its own approval.
		return e.postApprovedReply(ctx, jc)
	}
	// Only now, with the PR still open, is the worktree needed.
	if err := e.requireWorktree(ctx, jc); err != nil {
		return err
	}
	if err := e.ensureForkRemote(ctx, jc); err != nil {
		return err
	}
	// A fix committed by an earlier pass whose push failed is pushed now,
	// instead of asking an agent to fix an already fixed tree again.
	head, err := jc.gh.HeadSHA(ctx, job.Worktree)
	if err != nil {
		return err
	}
	remote, err := jc.gh.RemoteBranchSHA(ctx, job.Worktree, jc.prof.ForkRemote, job.Branch)
	if err != nil {
		return err
	}
	if remote != "" && remote != head {
		if err := jc.gh.Fetch(ctx, job.Worktree, jc.prof.ForkRemote, job.Branch); err != nil {
			return err
		}
		ownRewrite := jc.prof.ForcePush && remote == job.HeadSHA
		if !ownRewrite && !jc.gh.IsAncestor(ctx, job.Worktree, remote, head) {
			// Someone (usually a maintainer) pushed to the PR branch: acting
			// on the old worktree would fix the wrong version.
			return block("the fork branch moved to %s, which the worktree does not contain; update the worktree from %s/%s, then re-run", short(remote), jc.prof.ForkRemote, job.Branch)
		}
		job.Note(e.now(), "babysit", "pushing local commits from an earlier pass")
		if job.VerifiedSHA != head {
			if out, err := e.verify(ctx, jc); err != nil {
				return block("verify fails on unpushed commit %s: %v\n%s", short(head), err, out)
			}
			if now, err := jc.gh.HeadSHA(ctx, job.Worktree); err != nil {
				return err
			} else if now != head {
				return fmt.Errorf("HEAD moved during verify (%s -> %s); retrying next pass", short(head), short(now))
			}
			job.VerifiedSHA = head
		}
		if err := e.ensureReviewed(ctx, jc, "unpushed commits"); err != nil {
			return err
		}
		if err := e.push(ctx, jc); err != nil {
			return err
		}
		return e.finishPending(ctx, jc)
	}
	if err := e.finishPending(ctx, jc); err != nil {
		return err
	}
	pushed := false
	if st.Mergeable == "CONFLICTING" {
		job.Note(e.now(), "babysit", "conflicts with %s: merging it", jc.prof.DefaultBranch)
		before, err := jc.gh.HeadSHA(ctx, job.Worktree)
		if err != nil {
			return err
		}
		resolved, err := e.updateBranch(ctx, jc)
		if err != nil {
			return err
		}
		merged, err := jc.gh.HeadSHA(ctx, job.Worktree)
		if err != nil {
			return err
		}
		if !resolved && before == job.ReviewedSHA {
			// A clean merge of the base into the reviewed commit.
			job.ReviewedSHA = merged
		}
		if out, err := e.verify(ctx, jc); err != nil {
			return block("verify fails after merging %s: %v\n%s", jc.prof.DefaultBranch, err, out)
		}
		job.VerifiedSHA = merged
		if err := e.ensureReviewed(ctx, jc, "conflict resolution"); err != nil {
			return err
		}
		if err := e.push(ctx, jc); err != nil {
			return err
		}
		pushed = true
	}
	if !pushed {
		if err := e.checks(ctx, jc, st.HeadRefOid); err != nil {
			return err
		}
	}
	if err := e.comments(ctx, jc); err != nil {
		return err
	}
	if job.Babysit == nil {
		job.Babysit = &state.BabysitState{}
	}
	job.Babysit.LastCheck = e.now()
	return nil
}

// finishPending completes a recorded comment fix once its commit is on the
// fork: posts the reply (once) and marks the comments handled.
func (e *Engine) finishPending(ctx context.Context, jc *jobCtx) error {
	job := jc.job
	if job.Babysit == nil || job.Babysit.Pending == nil {
		return nil
	}
	p := job.Babysit.Pending
	remote, err := jc.gh.RemoteBranchSHA(ctx, job.Worktree, jc.prof.ForkRemote, job.Branch)
	if err != nil {
		return err
	}
	if remote == "" || (remote != p.SHA && !jc.gh.IsAncestor(ctx, job.Worktree, p.SHA, remote)) {
		return nil // not pushed yet; the next pass pushes it first
	}
	if strings.TrimSpace(p.Reply) != "" {
		if _, err := e.comment(ctx, jc, p.ReplyID, job.PR, p.Reply, true); err != nil {
			return err
		}
	}
	for _, k := range p.Keys {
		job.MarkHandled(k)
	}
	job.Babysit.Pending = nil
	return nil
}

// postApprovedReply posts a drafted babysit reply once its gate has been
// approved, and marks the comments it answers as handled.
func (e *Engine) postApprovedReply(ctx context.Context, jc *jobCtx) error {
	job := jc.job
	g := job.Gate
	if g == nil || g.Stage != "babysit" || g.Kind != state.GatePRComment || !g.Approved {
		return nil
	}
	if _, err := e.comment(ctx, jc, g.Intent, job.PR, g.Body, true); err != nil {
		return err
	}
	for _, k := range g.Keys {
		job.MarkHandled(k)
	}
	job.Gate = nil
	return e.save(job)
}

// summarizeChecks counts check runs and commit statuses by outcome.
func summarizeChecks(sum *state.PRSummary, runs []ghx.CheckRun) {
	sum.ChecksPassed, sum.ChecksFailed, sum.ChecksPending, sum.ChecksRead = 0, 0, 0, true
	for _, r := range runs {
		switch {
		case r.Status != "completed":
			sum.ChecksPending++
		case r.Conclusion == "success" || r.Conclusion == "neutral" || r.Conclusion == "skipped":
			sum.ChecksPassed++
		default:
			sum.ChecksFailed++
		}
	}
}

// ensureReviewed reviews HEAD unless it is already the reviewed commit; an
// agent change made during babysit is never pushed unreviewed, including
// after a run that stopped at a failed review.
func (e *Engine) ensureReviewed(ctx context.Context, jc *jobCtx, what string) error {
	head, err := jc.gh.HeadSHA(ctx, jc.job.Worktree)
	if err != nil {
		return err
	}
	if head == jc.job.ReviewedSHA {
		return nil
	}
	return e.reviewChange(ctx, jc, what)
}

// reviewChange reviews the current change; real findings stop the job for a
// human instead of looping.
func (e *Engine) reviewChange(ctx context.Context, jc *jobCtx, what string) error {
	findings, reviewed, err := e.runReview(ctx, jc, "origin/"+jc.prof.DefaultBranch)
	if err != nil {
		return err
	}
	for _, f := range findings {
		if actionable(f) {
			jc.job.Findings = findings
			return block("review of the %s found problems (first: [%s] %s); a human should look before it is pushed", what, f.Severity, f.Title)
		}
	}
	jc.job.ReviewedSHA = reviewed
	return nil
}

// allChecks returns check runs and legacy commit statuses for ref, so CI
// that reports through statuses is not missed.
func allChecks(ctx context.Context, jc *jobCtx, ref string) ([]ghx.CheckRun, error) {
	runs, err := jc.gh.CheckRuns(ctx, jc.job.Upstream, ref)
	if err != nil {
		return nil, err
	}
	statuses, err := jc.gh.CommitStatuses(ctx, jc.job.Upstream, ref)
	if err != nil {
		return nil, err
	}
	return append(runs, statuses...), nil
}

var runIDRe = regexp.MustCompile(`/actions/runs/(\d+)`)

func failed(c ghx.CheckRun) bool {
	return c.Status == "completed" && (c.Conclusion == "failure" || c.Conclusion == "timed_out")
}

// checks classifies each failing check: if the same check also failed on
// one of the base branch's recent commits it is treated as unrelated and a
// maintainer is asked to re-run it; otherwise it is ours and the implement
// agent fixes it.
func (e *Engine) checks(ctx context.Context, jc *jobCtx, head string) error {
	job, prof := jc.job, jc.prof
	if head == "" {
		return nil
	}
	runs, err := allChecks(ctx, jc, head)
	if err != nil {
		return err
	}
	if job.Babysit != nil && job.Babysit.PR != nil {
		summarizeChecks(job.Babysit.PR, runs)
	}
	var failing []ghx.CheckRun
	for _, r := range runs {
		if failed(r) && !job.Handled("check:"+r.Name+":"+head) {
			failing = append(failing, r)
		}
	}
	if len(failing) == 0 {
		return nil
	}
	// Without the base branch's results there is no evidence either way:
	// return the error and classify on a later pass.
	baseFailed := map[string]string{}
	shas, err := jc.gh.CommitSHAs(ctx, job.Upstream, prof.DefaultBranch, 5)
	if err != nil {
		return fmt.Errorf("read recent %s commits: %w", prof.DefaultBranch, err)
	}
	for _, sha := range shas {
		baseRuns, err := allChecks(ctx, jc, sha)
		if err != nil {
			return fmt.Errorf("read checks of %s: %w", short(sha), err)
		}
		for _, r := range baseRuns {
			if failed(r) {
				if _, seen := baseFailed[r.Name]; !seen {
					baseFailed[r.Name] = sha
				}
			}
		}
	}
	for _, r := range failing {
		key := "check:" + r.Name + ":" + head
		if sha, unrelated := baseFailed[r.Name]; unrelated {
			body := fmt.Sprintf("The %s check failed here and also fails on a recent `%s` commit (%s), so it looks unrelated to this change. Could a maintainer re-run it?",
				quoteList([]string{r.Name}), prof.DefaultBranch, short(sha))
			if _, err := e.comment(ctx, jc, "rerun-"+intentKey(r.Name)+"-"+short(head), job.PR, body, true); err != nil {
				return err
			}
			job.MarkHandled(key)
			continue
		}
		log := ""
		if m := runIDRe.FindStringSubmatch(r.DetailsURL); m != nil {
			log, _ = jc.gh.FailedRunLog(ctx, job.Upstream, m[1])
		}
		job.Note(e.now(), "babysit", "check %s fails only on this branch: asking implement to fix", r.Name)
		before, err := jc.gh.HeadSHA(ctx, job.Worktree)
		if err != nil {
			return err
		}
		if _, err := e.change(ctx, jc, prompts.ImplementContext{CheckName: r.Name, CheckLog: log}, "fix: "+r.Name+" check"); err != nil {
			return err
		}
		if after, err := jc.gh.HeadSHA(ctx, job.Worktree); err != nil {
			return err
		} else if after == before {
			return block("the implement agent made no change for the failing check %s", r.Name)
		}
		if err := e.ensureReviewed(ctx, jc, "fix for "+r.Name); err != nil {
			return err
		}
		if err := e.push(ctx, jc); err != nil {
			return err
		}
		job.MarkHandled(key)
		return nil // one fix per pass; CI reruns on the new head
	}
	return nil
}

type commentsAnswer struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
	Reply  string `json:"reply"`
}

type incoming struct {
	key  string
	text string
}

func isBot(login, typ string) bool {
	return typ == "Bot" || strings.HasSuffix(login, "[bot]")
}

// comments hands new comments from others to the reply agent and acts on
// its decision.
func (e *Engine) comments(ctx context.Context, jc *jobCtx) error {
	job := jc.job
	self := e.Identity.Login
	var in []incoming
	issueComments, err := jc.gh.IssueComments(ctx, job.Upstream, job.PR)
	if err != nil {
		return err
	}
	for _, c := range issueComments {
		key := fmt.Sprintf("comment:%d", c.ID)
		if strings.EqualFold(c.User.Login, self) || isBot(c.User.Login, c.User.Type) || job.Handled(key) {
			continue
		}
		in = append(in, incoming{key, "@" + c.User.Login + ": " + c.Body})
	}
	reviewComments, err := jc.gh.ReviewComments(ctx, job.Upstream, job.PR)
	if err != nil {
		return err
	}
	for _, c := range reviewComments {
		key := fmt.Sprintf("review-comment:%d", c.ID)
		if strings.EqualFold(c.User.Login, self) || isBot(c.User.Login, "") || job.Handled(key) {
			continue
		}
		in = append(in, incoming{key, fmt.Sprintf("@%s on %s:%d: %s", c.User.Login, c.Path, c.Line, c.Body)})
	}
	reviews, err := jc.gh.Reviews(ctx, job.Upstream, job.PR)
	if err != nil {
		return err
	}
	for _, r := range reviews {
		key := fmt.Sprintf("review:%d", r.ID)
		if strings.EqualFold(r.User.Login, self) || isBot(r.User.Login, "") || job.Handled(key) || strings.TrimSpace(r.Body) == "" && r.State != "CHANGES_REQUESTED" {
			continue
		}
		in = append(in, incoming{key, fmt.Sprintf("@%s (review %s): %s", r.User.Login, r.State, r.Body)})
	}
	if len(in) == 0 {
		return nil
	}
	sort.SliceStable(in, func(a, b int) bool { return in[a].key < in[b].key })
	texts := make([]string, len(in))
	for i, c := range in {
		texts[i] = c.text
	}
	if job.Babysit == nil {
		job.Babysit = &state.BabysitState{}
	}
	var ans commentsAnswer
	issue := e.issueFor(ctx, jc)
	if _, err := e.agent(ctx, jc, "reply", agents.Task{Dir: job.Worktree, Prompt: prompts.Comments(issue, texts), Schema: prompts.CommentsSchema}, &ans); err != nil {
		return err
	}
	replyID := "reply-" + intentKey(in[0].key)
	switch ans.Action {
	case "none":
	case "reply":
		if strings.TrimSpace(ans.Reply) == "" {
			break
		}
		if e.Cfg.GateFor("babysit") == config.GateConfirm {
			// The reply speaks for you: with a confirm gate it is shown
			// first, and posted as approved (or edited) by a later pass.
			keys := make([]string, len(in))
			for i, c := range in {
				keys[i] = c.key
			}
			job.Gate = &state.Gate{Stage: "babysit", Kind: state.GatePRComment, Target: fmt.Sprintf("%s#%d", job.Upstream, job.PR),
				Summary: fmt.Sprintf("post this reply on PR #%d (it answers %d new comment(s)):", job.PR, len(in)),
				Body:    ans.Reply, Intent: replyID, Keys: keys, PreparedAt: e.now()}
			if !e.confirmGate(job, "babysit") {
				return wait("%sbabysit reply (re-run with --yes to approve)", confirmPrefix)
			}
			return e.postApprovedReply(ctx, jc)
		}
		if _, err := e.comment(ctx, jc, replyID, job.PR, ans.Reply, true); err != nil {
			return err
		}
	case "fix":
		keys := make([]string, len(in))
		for i, c := range in {
			keys[i] = c.key
		}
		before, err := jc.gh.HeadSHA(ctx, job.Worktree)
		if err != nil {
			return err
		}
		if _, err := e.change(ctx, jc, prompts.ImplementContext{Comments: texts}, "fix: address review comments"); err != nil {
			return err
		}
		if after, err := jc.gh.HeadSHA(ctx, job.Worktree); err != nil {
			return err
		} else if after == before {
			return block("review comments asked for a fix but the implement agent made no change")
		}
		head, err := jc.gh.HeadSHA(ctx, job.Worktree)
		if err != nil {
			return err
		}
		// From here on the fix exists locally: record the batch so an
		// interrupted push or reply is finished, not re-fixed, next time.
		job.Babysit.Pending = &state.PendingFix{Keys: keys, Reply: ans.Reply, ReplyID: replyID, SHA: head}
		if err := e.save(job); err != nil {
			return err
		}
		if err := e.ensureReviewed(ctx, jc, "fix for review comments"); err != nil {
			return err
		}
		if err := e.push(ctx, jc); err != nil {
			return err
		}
		return e.finishPending(ctx, jc)
	default: // "human" or anything unexpected
		return block("review comments need a human: %s", ans.Reason)
	}
	for _, c := range in {
		job.MarkHandled(c.key)
	}
	return nil
}
