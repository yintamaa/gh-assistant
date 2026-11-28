package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/state"
)

func TestAgentCallsRecordUsage(t *testing.T) {
	e := newEnv(t, "")
	job := e.newJob()
	e.eng.Until = "implement"
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	if len(job.Attempts) != 2 {
		t.Fatalf("attempts %+v", job.Attempts)
	}
	for _, a := range job.Attempts {
		// codex: 1000 input (333 of it cached) and 200 output.
		if a.Usage == nil || a.Usage.Total() != 1200 || a.Usage.CacheRead != 333 || a.Usage.Output != 200 {
			t.Fatalf("attempt %s usage %+v", a.Role, a.Usage)
		}
	}
	if got := job.Usage().Total(); got != 2400 {
		t.Fatalf("job usage %d", got)
	}
}

func TestCodexReviewUsageComesFromItsSessionLog(t *testing.T) {
	e := newEnv(t, "")
	job := e.newJob()
	job.Executions["review"] = job.Executions["implement"] // codex review
	e.writeAgents(agentWorld{Fit: true, Reviews: []int{1}})
	if err := e.eng.Store.Save(job, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.eng.Until = "review"
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	var found bool
	for _, a := range job.Attempts {
		if a.Role == "review" && a.Session != "" {
			found = true
			if a.Usage == nil || a.Usage.Total() != 1200 {
				t.Fatalf("review usage %+v", a.Usage)
			}
		}
	}
	if !found {
		t.Fatalf("no codex review attempt with a session: %+v", job.Attempts)
	}
}

func TestPerJobBudgetStopsWithoutFallback(t *testing.T) {
	e := newEnv(t, `, "budget": {"perJobTokens": 2000, "countCacheReads": true}`)
	e.writeAgents(agentWorld{Fit: true, Fail: map[string]bool{"codex": true}})
	job := e.newJob()
	job.Executions["triage"] = job.Executions["review"] // claude triage, 1200 tokens
	if err := e.eng.Store.Save(job, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	if job.Status != state.StatusBlocked || !strings.HasPrefix(job.Reason, "token budget exceeded (this job used 2.4K of 2K") {
		t.Fatalf("status=%s reason=%q", job.Status, job.Reason)
	}
	// Implement's codex failed after spending 1200 tokens; the claude
	// fallback is not tried.
	if roles := strings.Join(e.readAgents().Roles, ","); roles != "claude:triage,codex:failed" {
		t.Fatalf("roles %s", roles)
	}
}

func TestBudgetIsCheckedOnTheResult(t *testing.T) {
	e := newEnv(t, `, "budget": {"perJobTokens": 1000, "countCacheReads": true}`)
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	// Triage succeeded but went over: the job stops before claiming.
	if job.Status != state.StatusBlocked || job.Stage != "triage" || !strings.Contains(job.Reason, budgetPrefix) {
		t.Fatalf("stage=%s status=%s reason=%q", job.Stage, job.Status, job.Reason)
	}
	if n := len(e.readWorld().Comments); n != 0 {
		t.Fatalf("%d comments written", n)
	}
}

func TestDayBudgetCountsOwnCallsAndPausesWatch(t *testing.T) {
	e := newEnv(t, `, "budget": {"perDayTokens": 3000, "perJobTokens": 0, "countCacheReads": true}, "watch": {"autoRun": true}`)
	// Another job already used 2900 tokens today; one from yesterday does
	// not count.
	other := &state.Job{ID: "demo-9", Repo: "demo", Upstream: "example/demo", Issue: 9, Stage: "implement", Status: state.StatusBlocked,
		Attempts: []state.Attempt{
			{Role: "implement", Agent: "codex:m", At: time.Now(), OK: true, Usage: usageOf(2900)},
			{Role: "implement", Agent: "codex:m", At: time.Now().AddDate(0, 0, -1), OK: true, Usage: usageOf(50000)},
		}}
	if err := e.eng.Store.Save(other, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, _ := e.eng.DayBudgetLeft("demo"); !ok {
		t.Fatal("2900 of 3000 should leave budget")
	}
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	// A spent day budget pauses the job; it is not stopped for a person.
	if job.Status != state.StatusWaiting || !strings.Contains(job.Reason, "gh-assistant used 4.1K of 3K tokens today") {
		t.Fatalf("status=%s reason=%q", job.Status, job.Reason)
	}
	ok, reason := e.eng.DayBudgetLeft("demo")
	if ok || !strings.HasPrefix(reason, budgetPrefix) {
		t.Fatalf("budget left %v %q", ok, reason)
	}
	// watch does not resume the job while the day budget is spent.
	before := e.readAgents().Calls
	var opt WatchOptions
	e.eng.babysitOnce(context.Background(), &opt)
	if after := e.readAgents().Calls; after != before {
		t.Fatalf("watch made %d agent calls with the day budget spent", after-before)
	}
}

func usageOf(n int64) *agents.Usage { return &agents.Usage{Input: n} }

func TestBudgetSpentOnPRTextStopsBeforeThePR(t *testing.T) {
	// triage, implement and review use 1200 each; the reply agent writing
	// the PR text goes over 4000.
	e := newEnv(t, `, "budget": {"perJobTokens": 4000, "countCacheReads": true}`)
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job = e.reload(job)
	if job.Status != state.StatusBlocked || job.Stage != "submit" || !strings.HasPrefix(job.Reason, budgetPrefix) {
		t.Fatalf("stage=%s status=%s reason=%q", job.Stage, job.Status, job.Reason)
	}
	if prs := e.readWorld().PRs; len(prs) != 0 {
		t.Fatalf("a PR was opened: %+v", prs)
	}
}

func TestUnreadableJobFilePausesDayBudgets(t *testing.T) {
	e := newEnv(t, "")
	if ok, _ := e.eng.DayBudgetLeft("demo"); !ok {
		t.Fatal("no usage yet")
	}
	if err := os.MkdirAll(filepath.Join(e.eng.Store.Dir, "jobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.eng.Store.Dir, "jobs", "demo-7.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, reason := e.eng.DayBudgetLeft("demo"); ok || !strings.Contains(reason, "could not be read") {
		t.Fatalf("budget left %v %q", ok, reason)
	}
}

func TestCacheReadsDoNotCountByDefault(t *testing.T) {
	// 1200-token claude calls hold 400 cache reads: triage counts 800.
	e := newEnv(t, `, "budget": {"perJobTokens": 1000}`)
	job := e.newJob()
	job.Executions["triage"] = job.Executions["review"]
	if err := e.eng.Store.Save(job, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.eng.Until = "triage"
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if job = e.reload(job); job.Status == state.StatusBlocked || job.Stage != "claim" {
		t.Fatalf("stage=%s status=%s reason=%q", job.Stage, job.Status, job.Reason)
	}
}

func TestSpentDayBudgetStillBabysits(t *testing.T) {
	e := newEnv(t, "")
	job := e.newJob()
	if err := e.eng.Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if job = e.reload(job); job.Stage != "babysit" {
		t.Fatalf("stage=%s status=%s reason=%q", job.Stage, job.Status, job.Reason)
	}
	// The day budget is spent; the PR gets merged.
	e.eng.Cfg.Config.Budget.PerDayTokens = 1
	if ok, _ := e.eng.DayBudgetLeft(job.Repo); ok {
		t.Fatal("budget should be spent")
	}
	e.updateWorld(func(w *world) { w.PRs[0].State = "MERGED" })
	before := e.readAgents().Calls
	var opt WatchOptions
	e.eng.babysitOnce(context.Background(), &opt)
	if job = e.reload(job); job.Status != state.StatusDone || job.Outcome != "merged" {
		t.Fatalf("status=%s outcome=%s reason=%q", job.Status, job.Outcome, job.Reason)
	}
	if after := e.readAgents().Calls; after != before {
		t.Fatalf("%d agent calls with the day budget spent", after-before)
	}
}
