package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// githubWriter is the only path through which the pipeline writes to GitHub.
// The real implementation is a ghx client with Policy.GitHubWrites, created
// only when Engine.AllowWrites is set; otherwise refusingWriter is used.
// Callers never use it directly: every write goes through Engine.write, which
// records an intent, performs the write, reads it back and stores a receipt.
type githubWriter interface {
	PostIssueComment(ctx context.Context, repo string, number int, body string) (string, error)
	PostPRComment(ctx context.Context, repo string, number int, body string) (string, error)
	CreatePR(ctx context.Context, repo, base, head, title, body string, draft bool) (string, error)
	Push(ctx context.Context, dir, remote, src, branch, lease string) error
}

// refusingWriter refuses every write (dry runs, read-only commands).
type refusingWriter struct{}

func (refusingWriter) PostIssueComment(context.Context, string, int, string) (string, error) {
	return "", fmt.Errorf("issue comment: %w", ghx.ErrWriteRefused)
}

func (refusingWriter) PostPRComment(context.Context, string, int, string) (string, error) {
	return "", fmt.Errorf("pr comment: %w", ghx.ErrWriteRefused)
}

func (refusingWriter) CreatePR(context.Context, string, string, string, string, string, bool) (string, error) {
	return "", fmt.Errorf("pr create: %w", ghx.ErrWriteRefused)
}

func (refusingWriter) Push(context.Context, string, string, string, string, string) error {
	return fmt.Errorf("push: %w", ghx.ErrWriteRefused)
}

// writeOp is one external write with its read-back.
type writeOp struct {
	id, kind, target, expect string
	// readback reports whether the write is already visible on GitHub and
	// returns its receipt (URL, sha).
	readback func(ctx context.Context) (receipt string, found bool, err error)
	perform  func(ctx context.Context) (receipt string, err error)
}

// readbackAttempts allows for brief API lag after a write.
const readbackAttempts = 3

func (e *Engine) readback(ctx context.Context, op writeOp) (string, bool, error) {
	var lastErr error
	for i := 0; i < readbackAttempts; i++ {
		if i > 0 && e.ReadbackDelay > 0 {
			select {
			case <-ctx.Done():
				return "", false, ctx.Err()
			case <-time.After(e.ReadbackDelay):
			}
		}
		r, found, err := op.readback(ctx)
		if err == nil && found {
			return r, true, nil
		}
		lastErr = err
	}
	return "", false, lastErr
}

// write performs op at most once across runs and crashes:
//
//  1. a completed intent returns its receipt without touching GitHub;
//  2. otherwise read back first: if an earlier run performed the write and
//     crashed before recording the receipt, the write is found and recorded;
//  3. otherwise persist a pending intent, perform the write, and read back;
//     the receipt is stored only when the read-back confirms the write.
//
// A write whose read-back does not confirm it is marked "mismatch" and the
// job blocks for a human. A failed or unknown write stays pending, so the
// next run reads back again before deciding to retry.
func (e *Engine) write(ctx context.Context, job *state.Job, op writeOp) (string, error) {
	if in := job.Intent(op.id); in != nil {
		switch in.State {
		case state.IntentDone:
			return in.Receipt, nil
		case state.IntentMismatch:
			return "", block("write %s (%s %s) did not read back correctly earlier; check it on GitHub and edit the job file", op.id, op.kind, op.target)
		}
	}
	record := func(receipt string) (string, error) {
		in := job.Intent(op.id)
		if in == nil {
			in = job.AddIntent(state.Intent{ID: op.id, Kind: op.kind, Target: op.target, Expect: op.expect, CreatedAt: e.now()})
		}
		in.State, in.Receipt, in.Error, in.DoneAt = state.IntentDone, receipt, "", e.now()
		job.Note(e.now(), job.Stage, "%s %s confirmed: %s", op.kind, op.target, receipt)
		return receipt, e.save(job)
	}
	if e.Identity.Login == "" {
		return "", block("the GitHub login is unknown (check `gh auth status`); writes cannot be read back safely")
	}
	if r, found, err := op.readback(ctx); err != nil {
		return "", fmt.Errorf("read back %s before writing: %w", op.id, err)
	} else if found {
		return record(r)
	}
	if !e.AllowWrites {
		return "", fmt.Errorf("%s %s: %w", op.kind, op.target, ghx.ErrWriteRefused)
	}
	in := job.AddIntent(state.Intent{ID: op.id, Kind: op.kind, Target: op.target, Expect: op.expect, CreatedAt: e.now()})
	if err := e.save(job); err != nil {
		return "", fmt.Errorf("persist intent %s: %w", op.id, err)
	}
	performed, perr := op.perform(ctx)
	r, found, rerr := e.readback(ctx, op)
	if found {
		if r == "" {
			r = performed
		}
		return record(r)
	}
	in = job.Intent(op.id)
	switch {
	case perr != nil:
		in.Error = perr.Error()
		_ = e.save(job)
		if errors.Is(perr, ghx.ErrWriteRefused) {
			return "", block("refused: %v", perr)
		}
		return "", fmt.Errorf("%s %s: %w", op.kind, op.target, perr)
	case rerr != nil:
		in.Error = "read-back failed: " + rerr.Error()
		_ = e.save(job)
		return "", fmt.Errorf("read back %s: %w", op.id, rerr)
	}
	in.State, in.Error = state.IntentMismatch, "write reported success but read-back did not find it"
	if err := e.save(job); err != nil {
		return "", err
	}
	return "", block("%s %s: read-back did not confirm the write; stopping", op.kind, op.target)
}

// marker is appended to every comment so read-back can find it. It is an
// HTML comment, invisible when rendered.
func marker(jobID, intentID string) string {
	return fmt.Sprintf("<!-- gh-assistant job=%s intent=%s -->", jobID, intentID)
}

// findMarked looks for our comment carrying the marker for intent id.
func (e *Engine) findMarked(ctx context.Context, jc *jobCtx, id string, number int) (string, bool, error) {
	mark := marker(jc.job.ID, id)
	comments, err := jc.gh.IssueComments(ctx, jc.job.Upstream, number)
	if err != nil {
		return "", false, err
	}
	for _, c := range comments {
		if strings.Contains(c.Body, mark) && e.Identity.Login != "" && strings.EqualFold(c.User.Login, e.Identity.Login) {
			return c.URL, true, nil
		}
	}
	return "", false, nil
}

// comment posts body (plus the marker) on an issue or PR, once.
func (e *Engine) comment(ctx context.Context, jc *jobCtx, id string, number int, body string, pr bool) (string, error) {
	job := jc.job
	mark := marker(job.ID, id)
	full := strings.TrimRight(body, "\n") + "\n\n" + mark
	kind := "issue-comment"
	if pr {
		kind = "pr-comment"
	}
	return e.write(ctx, job, writeOp{
		id: id, kind: kind, target: fmt.Sprintf("%s#%d", job.Upstream, number),
		readback: func(ctx context.Context) (string, bool, error) {
			return e.findMarked(ctx, jc, id, number)
		},
		perform: func(ctx context.Context) (string, error) {
			if pr {
				return jc.w.PostPRComment(ctx, job.Upstream, number, full)
			}
			return jc.w.PostIssueComment(ctx, job.Upstream, number, full)
		},
	})
}

var nonKeyRe = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// intentKey makes a string safe for an intent ID. A digest of the original
// keeps names that differ only in punctuation or after the cut distinct.
func intentKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	k := nonKeyRe.ReplaceAllString(s, "-")
	if len(k) > 48 {
		k = k[:48]
	}
	return strings.Trim(k, "-") + "-" + hex.EncodeToString(sum[:4])
}

// push pushes HEAD of the worktree to the fork branch, once per sha. A
// diverged fork branch is never overwritten unless the profile allows
// force-pushing, and then only with a lease on the sha that was read.
func (e *Engine) push(ctx context.Context, jc *jobCtx) error {
	job, prof := jc.job, jc.prof
	sha, err := jc.gh.HeadSHA(ctx, job.Worktree)
	if err != nil {
		return err
	}
	if sha != job.ReviewedSHA {
		return block("refusing to push %s: it is not the reviewed commit (%s)", short(sha), short(job.ReviewedSHA))
	}
	if sha != job.VerifiedSHA {
		return block("refusing to push %s: it is not the verified commit (%s)", short(sha), short(job.VerifiedSHA))
	}
	// The remote's URLs may have changed since the stage started (agents
	// and scripts ran meanwhile): check them again right before writing.
	if err := e.ensureForkRemote(ctx, jc); err != nil {
		return err
	}
	remoteSHA, err := jc.gh.RemoteBranchSHA(ctx, job.Worktree, prof.ForkRemote, job.Branch)
	if err != nil {
		return fmt.Errorf("read fork branch: %w", err)
	}
	id := "push-" + short(sha)
	if in := job.Intent(id); in != nil && in.State == state.IntentDone && remoteSHA != sha {
		// The fork branch moved after this sha was pushed (deleted or reset):
		// the old receipt no longer describes GitHub, so push again.
		job.RemoveIntent(id)
	}
	lease := ""
	if remoteSHA != "" && remoteSHA != sha {
		if err := jc.gh.Fetch(ctx, job.Worktree, prof.ForkRemote, job.Branch); err != nil {
			return err
		}
		if !jc.gh.IsAncestor(ctx, job.Worktree, remoteSHA, sha) {
			if !prof.ForcePush {
				return block("fork branch %s has commits that are not in the worktree (%s); refusing to force-push", job.Branch, short(remoteSHA))
			}
			// Only history this job pushed itself may be rewritten; anything
			// else on the branch (a maintainer's commit, an old branch of the
			// same name) stops the job.
			if job.HeadSHA == "" || remoteSHA != job.HeadSHA {
				return block("fork branch %s is at %s, which this job did not push; refusing to overwrite it", job.Branch, short(remoteSHA))
			}
			lease = remoteSHA
		}
	}
	_, err = e.write(ctx, job, writeOp{
		id: id, kind: "push", target: prof.ForkRemote + ":" + job.Branch, expect: sha,
		readback: func(ctx context.Context) (string, bool, error) {
			got, err := jc.gh.RemoteBranchSHA(ctx, job.Worktree, prof.ForkRemote, job.Branch)
			return got, err == nil && got == sha, err
		},
		perform: func(ctx context.Context) (string, error) {
			return sha, jc.w.Push(ctx, job.Worktree, prof.ForkRemote, sha, job.Branch, lease)
		},
	})
	if err == nil {
		job.HeadSHA = sha
	}
	return err
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
