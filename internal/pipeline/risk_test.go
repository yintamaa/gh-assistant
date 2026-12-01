package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// defaultRisk restores the shipped risk checkpoints, which newEnv turns off
// so the other tests exercise the gates alone.
const defaultRisk = `, "risk": {"confirm": {"P0": ["start", "submit"], "P1": ["submit"], "P2": []}}`

func issueComments(e *env) int {
	n := 0
	for _, c := range e.readWorld().Calls {
		if len(c) > 1 && c[0] == "issue" && c[1] == "comment" {
			n++
		}
	}
	return n
}

// Triage calls it P2, but the diff changes the project's code: P1, and with
// the default checkpoints the PR waits for a person; the claim did not.
func TestRiskP1WaitsBeforeSubmit(t *testing.T) {
	e := newEnv(t, defaultRisk)
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "submit")
	if job.Risk == nil || job.Risk.Level != "P1" || job.Risk.DiffSHA == "" {
		t.Fatalf("risk %+v", job.Risk)
	}
	reasons := strings.Join(job.Risk.Reasons, "; ")
	if !strings.Contains(reasons, "the fake agent says P2") || !strings.Contains(reasons, "diff: changes the project's code in 1 file") {
		t.Fatalf("reasons: %s", reasons)
	}
	if !strings.HasPrefix(g.Risk, "P1 (low risk)") || !strings.HasPrefix(g.Describe(), "Risk: P1 (low risk)") {
		t.Fatalf("risk %q, describe %q", g.Risk, g.Describe())
	}
	if in := job.Intent("claim"); in == nil || in.State != state.IntentDone || len(e.readWorld().PRs) != 0 {
		t.Fatalf("claim %+v, PRs %d", in, len(e.readWorld().PRs))
	}
	if err := e.eng.Approve(context.Background(), job, Approval{Stage: "submit", Token: g.Token()}); err != nil {
		t.Fatal(err)
	}
	if job = e.reload(job); len(e.readWorld().PRs) != 1 || job.Stage != "babysit" {
		t.Fatalf("after approval: stage %s, PRs %d", job.Stage, len(e.readWorld().PRs))
	}
}

// A P0 issue waits before the claim: nothing is posted until a person agrees.
func TestRiskP0WaitsBeforeTheClaim(t *testing.T) {
	e := newEnv(t, defaultRisk)
	e.writeAgents(agentWorld{Fit: true, Risk: "P0"})
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "claim")
	if g.Risk != "P0 (high risk) (triage agent: the fake agent says P0)" || issueComments(e) != 0 {
		t.Fatalf("risk %q, comments %d", g.Risk, issueComments(e))
	}
}

// Without a claim comment, start is the worktree: a P0 job waits before any
// code is written.
func TestRiskStartIsTheWorktreeWithoutAClaim(t *testing.T) {
	e := newEnv(t, defaultRisk+`, "gates": {"claim": "off"}`)
	e.writeAgents(agentWorld{Fit: true, Risk: "P0"})
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "worktree")
	if !strings.Contains(g.Summary, "start work on example/demo#1") || e.readAgents().ImplementCalls != 0 {
		t.Fatalf("summary %q, implement calls %d", g.Summary, e.readAgents().ImplementCalls)
	}
}

// The diff raises the level: P1 needs nobody here, but the branch touches
// CI, which is P0.
func TestRiskRisesFromTheDiff(t *testing.T) {
	e := newEnv(t, `, "risk": {"confirm": {"P0": ["submit"], "P1": [], "P2": []}}`)
	e.writeAgents(agentWorld{Fit: true, Risk: "P1", ImplementFile: ".github/workflows/ci.yml"})
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	waitingGate(t, job, "submit")
	if job.Risk.Level != "P0" || !strings.Contains(strings.Join(job.Risk.Reasons, "; "), ".github/workflows/ci.yml (CI)") {
		t.Fatalf("risk %+v", job.Risk)
	}
}

// The level never goes down: triage said P0, the diff is only P1.
func TestRiskNeverDrops(t *testing.T) {
	e := newEnv(t, `, "risk": {"confirm": {"P0": ["submit"], "P1": [], "P2": []}}`)
	e.writeAgents(agentWorld{Fit: true, Risk: "P0"})
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	waitingGate(t, job, "submit")
	if job.Risk.Level != "P0" {
		t.Fatalf("risk %+v", job.Risk)
	}
}

// A job with no assessment (triaged before risk levels existed) counts as
// P0 at start.
func TestRiskUnknownCountsAsHigh(t *testing.T) {
	e := newEnv(t, defaultRisk)
	job := e.newJob()
	job.Stage = "claim"
	job.Title = "Bug in demo"
	job.Triage = &state.Triage{Fit: true, Plan: "fix it", ETA: "1 day"}
	if err := e.eng.Store.Save(job, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	if g := waitingGate(t, job, "claim"); g.Risk != "" {
		t.Fatalf("an unassessed job has no risk line: %q", g.Risk)
	}
}

// Start at the worktree is decided by what the job did: turning the claim
// back on while a P0 job waits there does not count as a posted claim.
func TestRiskStartSurvivesAClaimTurnedBackOn(t *testing.T) {
	e := newEnv(t, defaultRisk+`, "gates": {"claim": "off"}`)
	e.writeAgents(agentWorld{Fit: true, Risk: "P0"})
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	waitingGate(t, e.reload(job), "worktree")
	cfg := *e.cfg // claim back to auto
	cfg.Config.Gates = map[string]string{"claim": "auto", "submit": "auto"}
	e.eng.Cfg = &cfg
	if err := e.eng.Run(context.Background(), e.reload(job)); err != nil {
		t.Fatal(err)
	}
	waitingGate(t, e.reload(job), "worktree")
	if n := e.readAgents().ImplementCalls; n != 0 {
		t.Fatalf("work started without approval: implement calls %d", n)
	}
}

// Merging the base branch can move the change into a high-risk path (a file
// renamed upstream): the merged branch is graded again and nothing is pushed
// until a person agrees.
func TestRiskRisesAfterMergingTheBase(t *testing.T) {
	e := newEnv(t, `, "risk": {"confirm": {"P0": ["submit"], "P1": [], "P2": []}}`)
	e.writeAgents(agentWorld{Fit: true, Risk: "P1", ImplementFile: "README.md"})
	job := e.newJob()
	e.eng.Until = "review"
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	up := filepath.Join(e.root, "up-clone")
	gitRun(t, e.root, "clone", "-q", filepath.Join(e.root, "upstream.git"), up)
	if err := os.MkdirAll(filepath.Join(up, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, up, "mv", "README.md", ".github/README.md")
	gitRun(t, up, "-c", "user.name=u", "-c", "user.email=u@example.com", "commit", "-q", "-m", "move the readme")
	gitRun(t, up, "push", "-q", "origin", "main")
	e.eng.Until = ""
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "submit")
	if job.Risk.Level != "P0" || !strings.HasPrefix(g.Risk, "P0") || !strings.Contains(g.Risk, ".github/README.md (CI)") {
		t.Fatalf("risk %+v, gate risk %q", job.Risk, g.Risk)
	}
	if refs := gitRun(t, e.root, "ls-remote", e.fork); strings.Contains(refs, job.Branch) {
		t.Fatalf("pushed before approval: %s", refs)
	}
}

// The user's own submit gate counts too: a P1 change approved there that
// turns P0 after the merge is asked again, even though risk.confirm asks
// for nothing.
func TestRiskRiseAfterMergeHonoursTheSubmitGate(t *testing.T) {
	e := newEnv(t, `, "gates": {"submit": "confirm"}, "risk": {"confirm": {"P0": [], "P1": [], "P2": []}}`)
	e.writeAgents(agentWorld{Fit: true, Risk: "P1", ImplementFile: "README.md"})
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "submit")
	up := filepath.Join(e.root, "up-clone")
	gitRun(t, e.root, "clone", "-q", filepath.Join(e.root, "upstream.git"), up)
	if err := os.MkdirAll(filepath.Join(up, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, up, "mv", "README.md", ".github/README.md")
	gitRun(t, up, "-c", "user.name=u", "-c", "user.email=u@example.com", "commit", "-q", "-m", "move the readme")
	gitRun(t, up, "push", "-q", "origin", "main")
	if err := e.eng.Approve(context.Background(), job, Approval{Stage: "submit", Token: g.Token()}); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	ng := waitingGate(t, job, "submit")
	if !strings.HasPrefix(ng.Risk, "P0") || ng.Token() == g.Token() {
		t.Fatalf("gate risk %q (token changed: %v)", ng.Risk, ng.Token() != g.Token())
	}
	if refs := gitRun(t, e.root, "ls-remote", e.fork); strings.Contains(refs, job.Branch) {
		t.Fatalf("pushed with the P1 approval: %s", refs)
	}
}

// New reasons at the same level refresh the gate's risk line and its token,
// and keep the text a person edited.
func TestRiskReasonsRefreshTheGate(t *testing.T) {
	e := newEnv(t, `, "risk": {"confirm": {"P0": ["submit"], "P1": ["submit"], "P2": []}}`)
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "submit")
	job.Gate.Body, job.Gate.Edited = "Edited description.\n\nFixes #1", true
	if err := e.eng.Store.Save(job, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The profile now marks the changed file as high risk.
	cfg := *e.cfg
	cfg.Profiles = map[string]profiles.Profile{}
	for id, p := range e.cfg.Profiles {
		cfg.Profiles[id] = p
	}
	p := cfg.Profiles["demo"]
	p.Risk = &profiles.Risk{HighPaths: []string{"fix.txt"}}
	cfg.Profiles["demo"] = p
	e.eng.Cfg = &cfg
	if err := e.eng.Run(context.Background(), e.reload(job)); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	ng := waitingGate(t, job, "submit")
	if ng.Token() == g.Token() || !strings.Contains(ng.Risk, "repository high-risk path fix.txt") || ng.Body != "Edited description.\n\nFixes #1" {
		t.Fatalf("risk %q body %q", ng.Risk, ng.Body)
	}
}

// Same level, new reasons: a P0 change approved for one reason that the
// merge makes P0 for another as well is asked again.
func TestRiskNewReasonAfterMergeIsAskedAgain(t *testing.T) {
	e := newEnv(t, `, "risk": {"confirm": {"P0": ["submit"], "P1": [], "P2": []}}`)
	e.writeAgents(agentWorld{Fit: true, Risk: "P0", ImplementFile: "README.md"})
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	g := waitingGate(t, job, "submit")
	up := filepath.Join(e.root, "up-clone")
	gitRun(t, e.root, "clone", "-q", filepath.Join(e.root, "upstream.git"), up)
	if err := os.MkdirAll(filepath.Join(up, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, up, "mv", "README.md", ".github/README.md")
	gitRun(t, up, "-c", "user.name=u", "-c", "user.email=u@example.com", "commit", "-q", "-m", "move the readme")
	gitRun(t, up, "push", "-q", "origin", "main")
	if err := e.eng.Approve(context.Background(), job, Approval{Stage: "submit", Token: g.Token()}); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	if ng := waitingGate(t, job, "submit"); !strings.Contains(ng.Risk, ".github/README.md (CI)") {
		t.Fatalf("gate risk %q", ng.Risk)
	}
	if refs := gitRun(t, e.root, "ls-remote", e.fork); strings.Contains(refs, job.Branch) {
		t.Fatalf("pushed with the earlier approval: %s", refs)
	}
}
