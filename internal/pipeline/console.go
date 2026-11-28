package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/yintamaa/gh-assistant/internal/state"
)

// Errors returned by the actions below.
var (
	// ErrNoGate means the job is not waiting at a confirm gate.
	ErrNoGate = errors.New("the job is not waiting at a confirm gate")
	// ErrGateChanged means the gate was prepared again (or approved
	// elsewhere) after it was shown; reload it before approving.
	ErrGateChanged = errors.New("the gate changed since it was shown; reload it")
)

// Limits for edited gate text. GitHub rejects bodies over 65536 characters;
// the marker is appended to every body.
const (
	maxGateBody  = 60000
	maxGateTitle = 200
)

// Approval approves one pending confirm gate. Token is the Gate.Token that
// was shown. Title and Body, when set, replace the gate's text first.
type Approval struct {
	Stage string
	Token string
	Title *string
	Body  *string
}

// CheckApproval reports whether a would approve job's pending gate, without
// taking the job's lock; Approve checks again under it.
func CheckApproval(job *state.Job, a Approval) error {
	g := PendingGate(job)
	if g == nil || g.Stage != a.Stage {
		return ErrNoGate
	}
	if g.Token() != a.Token {
		return ErrGateChanged
	}
	edited := *g
	return applyEdit(&edited, a, job.Issue)
}

// applyEdit replaces the gate's text with an edit. Only text that is
// written to GitHub can be edited, and an edit cannot carry the marker that
// read-back uses to recognise our own writes.
func applyEdit(g *state.Gate, a Approval, issue int) error {
	if a.Title == nil && a.Body == nil {
		return nil
	}
	if !g.Editable() {
		return fmt.Errorf("the %s gate has no text to edit", g.Stage)
	}
	if a.Title != nil {
		if g.Kind != state.GatePRCreate {
			return fmt.Errorf("only a pull request has a title")
		}
		title := strings.TrimSpace(*a.Title)
		switch {
		case title == "":
			return fmt.Errorf("the title is empty")
		case strings.ContainsAny(title, "\r\n"):
			return fmt.Errorf("the title must be one line")
		case utf8.RuneCountInString(title) > maxGateTitle:
			return fmt.Errorf("the title is longer than %d characters", maxGateTitle)
		}
		g.Title = title
	}
	if a.Body != nil {
		body := strings.ReplaceAll(*a.Body, "\r\n", "\n")
		switch {
		case strings.TrimSpace(body) == "":
			return fmt.Errorf("the text is empty")
		case len(body) > maxGateBody:
			return fmt.Errorf("the text is longer than %d bytes", maxGateBody)
		case !utf8.ValidString(body):
			return fmt.Errorf("the text is not valid UTF-8")
		case strings.Contains(body, "<!-- gh-assistant"):
			return fmt.Errorf("the text must not contain a gh-assistant marker")
		case g.Kind == state.GatePRCreate && !hasIssueRef(fixesRe.FindAllStringSubmatch(body, -1), issue):
			return fmt.Errorf("the description must keep a closing reference to the issue, such as \"Fixes #%d\"", issue)
		}
		g.Body = body
	}
	g.Edited = true
	return nil
}

// Approve approves job's pending gate (applying an edit first) and runs the
// job on from there, as `run` would: the stage writes through the same
// guarded writer, and any later confirm gate waits again. Only the gate
// with a.Token is approved; if it changed, the job keeps waiting and
// ErrGateChanged is returned.
func (e *Engine) Approve(ctx context.Context, job *state.Job, a Approval) error {
	eng := *e
	eng.approving, eng.approvingToken = a.Stage, a.Token
	asked := false
	var refused error
	eng.Confirm = func(j *state.Job, stage, _ string) bool {
		if asked {
			return false
		}
		asked = true
		g := j.Gate
		switch {
		case stage != a.Stage || g == nil || g.Stage != stage:
			refused = ErrNoGate
		case g.Token() != a.Token:
			refused = ErrGateChanged
		default:
			refused = applyEdit(g, a, j.Issue)
		}
		if refused != nil {
			return false
		}
		how := "approved"
		if g.Edited {
			how = "approved with edited text"
		}
		j.Note(e.now(), stage, "%s gate %s", stage, how)
		return true
	}
	err := eng.Run(ctx, job)
	if refused != nil {
		return errors.Join(refused, err)
	}
	if !asked && err == nil {
		// The job was already finished: nothing was approved.
		return ErrGateChanged
	}
	return err
}

// Reject stops a job waiting at a confirm gate for a person. Nothing is
// written to GitHub; the job can be resumed (the gate is prepared again) or
// abandoned.
func (e *Engine) Reject(job *state.Job, token, reason string) error {
	unlock, err := e.lockFresh(job)
	if err != nil {
		return err
	}
	defer unlock()
	g := PendingGate(job)
	if g == nil {
		return ErrNoGate
	}
	if token != g.Token() {
		return ErrGateChanged
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "no reason given"
	}
	job.Status, job.Reason = state.StatusBlocked, "rejected at the "+g.Stage+" gate: "+reason
	job.Gate = nil
	job.Note(e.now(), job.Stage, "%s", job.Reason)
	return e.save(job)
}

// Resume runs a waiting or blocked job without approving anything: a
// confirm gate is prepared (or kept) and waits again.
func (e *Engine) Resume(ctx context.Context, job *state.Job) error {
	eng := *e
	eng.Confirm = nil
	return eng.Run(ctx, job)
}
