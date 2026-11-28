package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/state"
)

func strp(s string) *string { return &s }

func waitingGate(t *testing.T, job *state.Job, stage string) *state.Gate {
	t.Helper()
	g := PendingGate(job)
	if g == nil || g.Stage != stage {
		t.Fatalf("not waiting at %s: stage=%s status=%s reason=%q gate=%+v", stage, job.Stage, job.Status, job.Reason, job.Gate)
	}
	return g
}

func TestGateShowsTheExactClaimTextAndPostsTheEdit(t *testing.T) {
	e := newEnv(t, `, "gates": {"claim": "confirm", "submit": "confirm"}`)
	var asked string
	e.eng.Confirm = func(job *state.Job, stage, summary string) bool { asked = summary; return false }
	job := e.newJob()
	// plan.Build records a claim text with placeholders when the job is
	// queued; the gate must show the text rendered from the triage verdict.
	job.ClaimText = "Claim: Bug in demo\nPlan: <written by the triage agent>"
	if err := e.eng.Store.Save(job, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "claim")
	if g.Kind != state.GateIssueComment || g.Body != "Claim: Bug in demo\nPlan: Add a test, then fix it." || !strings.Contains(asked, g.Body) {
		t.Fatalf("gate %+v, asked %q", g, asked)
	}
	// A stale token approves nothing.
	err := e.eng.Approve(context.Background(), job, Approval{Stage: "claim", Token: "stale"})
	if !errors.Is(err, ErrGateChanged) || len(e.readWorld().Comments) != 0 {
		t.Fatalf("stale token: err=%v comments=%d", err, len(e.readWorld().Comments))
	}
	job = e.reload(job)
	g = waitingGate(t, job, "claim")
	// An edit cannot smuggle in a read-back marker.
	if err := CheckApproval(job, Approval{Stage: "claim", Token: g.Token(), Body: strp("x <!-- gh-assistant job=demo-1 intent=claim -->")}); err == nil {
		t.Fatal("marker in edit accepted")
	}
	edited := "Claim: I will fix the demo bug.\nETA: two days"
	if err := e.eng.Approve(context.Background(), job, Approval{Stage: "claim", Token: g.Token(), Body: &edited}); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	w := e.readWorld()
	if countMarker(w, "claim") != 1 || !strings.HasPrefix(w.Comments[0].Body, edited+"\n\n<!-- gh-assistant") {
		t.Fatalf("claim comments %+v", w.Comments)
	}
	if job.ClaimText != edited || job.Intent("claim").State != state.IntentDone {
		t.Fatalf("claimText %q intent %+v", job.ClaimText, job.Intent("claim"))
	}
	// Only the approved gate passed: the job now waits at submit, with the
	// PR text the reply agent wrote.
	g = waitingGate(t, job, "submit")
	if g.Kind != state.GatePRCreate || g.Title != "fix: handle the bug" || !strings.Contains(g.Body, "Fixes #1") || len(w.PRs) != 0 {
		t.Fatalf("submit gate %+v prs=%d", g, len(w.PRs))
	}
	if err := e.eng.Approve(context.Background(), job, Approval{Stage: "submit", Token: g.Token(), Title: strp("fix(demo): handle the bug"), Body: strp("Edited description.\n\nFixes #1")}); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	w = e.readWorld()
	if len(w.PRs) != 1 || w.PRs[0].Title != "fix(demo): handle the bug" || !strings.HasPrefix(w.PRs[0].Body, "Edited description.\n\nFixes #1\n\n<!-- gh-assistant") {
		t.Fatalf("prs %+v", w.PRs)
	}
	if job.Stage != "babysit" || job.Gate != nil {
		t.Fatalf("stage=%s gate=%+v", job.Stage, job.Gate)
	}
}

func TestRejectStopsWithoutWriting(t *testing.T) {
	e := newEnv(t, `, "gates": {"claim": "confirm"}`)
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "claim")
	if err := e.eng.Reject(job, "wrong", "not now"); !errors.Is(err, ErrGateChanged) {
		t.Fatalf("stale reject: %v", err)
	}
	if err := e.eng.Reject(job, g.Token(), "the issue needs a design first"); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	if job.Status != state.StatusBlocked || !strings.Contains(job.Reason, "the issue needs a design first") || job.Gate != nil {
		t.Fatalf("status=%s reason=%q gate=%+v", job.Status, job.Reason, job.Gate)
	}
	if len(e.readWorld().Comments) != 0 {
		t.Fatal("reject wrote to GitHub")
	}
	if err := e.eng.Reject(job, g.Token(), "again"); !errors.Is(err, ErrNoGate) {
		t.Fatalf("second reject: %v", err)
	}
	// An approval of the rejected gate (from a page shown earlier) changes
	// nothing: the job stays stopped.
	if err := e.eng.Approve(context.Background(), job, Approval{Stage: "claim", Token: g.Token()}); !errors.Is(err, ErrGateChanged) {
		t.Fatalf("stale approval: %v", err)
	}
	if j := e.reload(job); j.Status != state.StatusBlocked || j.Gate != nil || len(e.readWorld().Comments) != 0 {
		t.Fatalf("stale approval changed the job: %s gate=%+v", j.Status, j.Gate)
	}
	// Resume prepares the gate again and waits; nothing is approved.
	if err := e.eng.Resume(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	waitingGate(t, job, "claim")
	if len(e.readWorld().Comments) != 0 {
		t.Fatal("resume wrote to GitHub")
	}
}

func TestBabysitReplyWaitsForApproval(t *testing.T) {
	e := newEnv(t, "")
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	if job.Stage != "babysit" {
		t.Fatalf("stage=%s reason=%s", job.Stage, job.Reason)
	}
	cfg := *e.cfg
	cfg.Config.Gates = map[string]string{"claim": "auto", "submit": "auto", "babysit": "confirm"}
	e.eng.Cfg = &cfg
	e.updateWorld(func(w *world) {
		w.Comments = append(w.Comments, fakeComment{ID: 700, Issue: job.PR, User: "maintainer", Body: "Why this approach?", CreatedAt: time.Now().UTC()})
	})
	a := e.readAgents()
	a.CommentsAction, a.CommentsReply = "reply", "Because it keeps the old behaviour."
	e.writeAgents(a)
	// The pass itself is approved; the reply it drafts is not.
	approvedOnce := false
	e.eng.Confirm = func(job *state.Job, stage, summary string) bool {
		if approvedOnce {
			return false
		}
		approvedOnce = true
		return true
	}
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "babysit")
	if g.Kind != state.GatePRComment || g.Body != "Because it keeps the old behaviour." || job.Handled("comment:700") {
		t.Fatalf("gate %+v handled=%v", g, job.Handled("comment:700"))
	}
	if countMarker(e.readWorld(), g.Intent) != 0 {
		t.Fatal("reply posted before approval")
	}
	lastCheck := job.Babysit.LastCheck
	// A comment that arrives after the draft is not part of what is approved.
	e.updateWorld(func(w *world) {
		w.Comments = append(w.Comments, fakeComment{ID: 701, Issue: job.PR, User: "maintainer", Body: "Also, please rename it.", CreatedAt: time.Now().UTC()})
	})
	if err := e.eng.Approve(context.Background(), job, Approval{Stage: "babysit", Token: g.Token(), Body: strp("It keeps the old behaviour; see the new test.")}); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	w := e.readWorld()
	if countMarker(w, g.Intent) != 1 || !job.Handled("comment:700") || job.Gate != nil {
		t.Fatalf("reply not posted once: handled=%v gate=%+v", job.Handled("comment:700"), job.Gate)
	}
	for _, c := range w.Comments {
		if strings.Contains(c.Body, "intent="+g.Intent+" -->") && !strings.HasPrefix(c.Body, "It keeps the old behaviour; see the new test.") {
			t.Fatalf("posted %q", c.Body)
		}
	}
	if job.Babysit.PR == nil || job.Babysit.PR.State != "OPEN" {
		t.Fatalf("PR summary %+v", job.Babysit.PR)
	}
	// Approving the reply did not approve a pass: the new comment is still
	// unhandled and no pass ran.
	if job.Handled("comment:701") || !job.Babysit.LastCheck.Equal(lastCheck) {
		t.Fatalf("the approval ran a pass: handled701=%v lastCheck %v -> %v", job.Handled("comment:701"), lastCheck, job.Babysit.LastCheck)
	}
}

func TestApprovalNeedsTheGateStillToBeConfirm(t *testing.T) {
	e := newEnv(t, `, "gates": {"claim": "confirm", "submit": "confirm"}`)
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "claim")
	// The gate is switched to auto after the text was shown: approving
	// must not run the stage (with or without the edit).
	cfg := *e.cfg
	cfg.Config.Gates = map[string]string{"claim": "auto", "submit": "confirm"}
	e.eng.Cfg = &cfg
	err := e.eng.Approve(context.Background(), job, Approval{Stage: "claim", Token: g.Token(), Body: strp("Claim: edited")})
	if !errors.Is(err, ErrGateChanged) || len(e.readWorld().Comments) != 0 {
		t.Fatalf("err=%v comments=%d", err, len(e.readWorld().Comments))
	}
	if j := e.reload(job); j.Status != state.StatusWaiting || j.Stage != "claim" {
		t.Fatalf("job changed: %s %s", j.Status, j.Stage)
	}
}

func TestEditedPRDescriptionKeepsTheIssueReference(t *testing.T) {
	job := &state.Job{ID: "demo-1", Issue: 1, Stage: "submit", Status: state.StatusWaiting, Reason: confirmPrefix + "submit",
		Gate: &state.Gate{Stage: "submit", Kind: state.GatePRCreate, Title: "fix: x", Body: "Body\n\nFixes #1"}}
	tok := job.Gate.Token()
	if err := CheckApproval(job, Approval{Stage: "submit", Token: tok, Body: strp("No reference here.")}); err == nil || !strings.Contains(err.Error(), "Fixes #1") {
		t.Fatalf("missing reference accepted: %v", err)
	}
	if err := CheckApproval(job, Approval{Stage: "submit", Token: tok, Body: strp("Other text.\n\nCloses #1")}); err != nil {
		t.Fatal(err)
	}
}

func TestGatePreparedAgainWhenItsTargetChanges(t *testing.T) {
	e := newEnv(t, `, "gates": {"claim": "auto", "submit": "confirm"}`)
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "submit")
	// The profile's default branch changes after the text was shown.
	cfg := *e.cfg
	cfg.Profiles = map[string]profiles.Profile{}
	for id, p := range e.cfg.Profiles {
		cfg.Profiles[id] = p
	}
	p := cfg.Profiles["demo"]
	p.DefaultBranch = "release"
	cfg.Profiles["demo"] = p
	e.eng.Cfg = &cfg
	err := e.eng.Approve(context.Background(), job, Approval{Stage: "submit", Token: g.Token()})
	if !errors.Is(err, ErrGateChanged) || len(e.readWorld().PRs) != 0 {
		t.Fatalf("err=%v prs=%d", err, len(e.readWorld().PRs))
	}
	job = e.reload(job)
	if ng := waitingGate(t, job, "submit"); ng.Token() == g.Token() || !strings.Contains(ng.Summary, "origin/release") {
		t.Fatalf("gate not prepared again: %+v", ng)
	}
}

func TestClaimWithUnknownOutcomeIsNotEditable(t *testing.T) {
	e := newEnv(t, `, "gates": {"claim": "confirm"}`)
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	waitingGate(t, job, "claim")
	shown := job.Gate.Token()
	// An earlier attempt recorded the intent and crashed; the gate it was
	// approved at is still on disk.
	job.AddIntent(state.Intent{ID: "claim", Kind: "issue-comment", Target: "example/demo#1", CreatedAt: time.Now()})
	if err := e.eng.Store.Save(job, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Resume(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "claim")
	if g.Editable() || !strings.Contains(g.Summary, "read back first") || g.Token() == shown {
		t.Fatalf("gate %+v", g)
	}
	if err := CheckApproval(job, Approval{Stage: "claim", Token: g.Token(), Body: strp("Claim: new text")}); err == nil {
		t.Fatal("edit of a locked gate accepted")
	}
}

func TestWatchLeavesJobsStoppedMeanwhileAlone(t *testing.T) {
	e := newEnv(t, `, "gates": {"claim": "confirm"}, "watch": {"autoRun": true}`)
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	stale := *e.reload(job) // what watch listed
	if err := e.eng.Reject(e.reload(job), stale.Gate.Token(), "not now"); err != nil {
		t.Fatal(err)
	}
	sched := *e.eng
	sched.scheduled = true
	sched.Confirm = func(*state.Job, string, string) bool { return true } // watch --yes
	if err := sched.Run(context.Background(), &stale); err != nil {
		t.Fatal(err)
	}
	if j := e.reload(job); j.Status != state.StatusBlocked || len(e.readWorld().Comments) != 0 {
		t.Fatalf("rejected job resumed: %s, %d comments", j.Status, len(e.readWorld().Comments))
	}
}
