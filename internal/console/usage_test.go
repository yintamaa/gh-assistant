package console

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/state"
	"github.com/yintamaa/gh-assistant/internal/usage"
)

func TestUsageEndpoint(t *testing.T) {
	logs := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(logs, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(logs, "codex"))
	now := time.Now()
	ts := now.UTC().Format(time.RFC3339)
	line := `{"type":"assistant","timestamp":"` + ts + `","cwd":"/nowhere/alpha","sessionId":"s","requestId":"r","message":{"id":"m","model":"claude-x","usage":{"input_tokens":10,"cache_creation_input_tokens":20,"cache_read_input_tokens":30,"output_tokens":40}}}` + "\n"
	p := filepath.Join(logs, "claude", "projects", "alpha", "s.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(line+line), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, Options{}, false)
	job := &state.Job{ID: "beta-1", Repo: "beta", Upstream: "acme/beta", Issue: 1, Stage: "implement", Status: state.StatusActive,
		Attempts: []state.Attempt{{Role: "triage", Agent: "codex:gpt-x", At: now, OK: true, Usage: &agents.Usage{Input: 900, Output: 100}}}}
	if err := (state.Store{Dir: h.home}).Save(job, now); err != nil {
		t.Fatal(err)
	}

	if code := h.getJSON("/api/usage", nil); code != http.StatusUnauthorized {
		t.Fatalf("without a session: %d", code)
	}
	h.login()
	var ov overviewView
	if code := h.getJSON("/api/overview", &ov); code != 200 || ov.Usage.Own != 1000 || ov.Usage.Machine != -1 || ov.Usage.Limit != 10_000_000 {
		t.Fatalf("overview usage %d %+v", code, ov.Usage)
	}
	var rep usage.Report
	if code := h.getJSON("/api/usage?days=7", &rep); code != 200 {
		t.Fatalf("usage: %d", code)
	}
	if rep.Days != 7 || rep.Totals.Today.Total() != 1100 || rep.Own.Today.Total() != 1000 || len(rep.Jobs) != 1 || rep.Budget.Today != 1000 {
		t.Fatalf("report %+v", rep)
	}
	if len(rep.Projects) != 2 || len(rep.Calendar) != usage.CalendarDays {
		t.Fatalf("projects %+v calendar %d", rep.Projects, len(rep.Calendar))
	}
	if code := h.getJSON("/api/overview", &ov); code != 200 || ov.Usage.Machine != 1100 {
		t.Fatalf("overview after the report %+v", ov.Usage)
	}
	for _, bad := range []string{"0", "91", "x"} {
		if code := h.getJSON("/api/usage?days="+bad, nil); code != http.StatusBadRequest {
			t.Fatalf("days=%s: %d", bad, code)
		}
	}
	var detail jobDetailView
	if code := h.getJSON("/api/jobs/beta-1", &detail); code != 200 || detail.Usage.Total() != 1000 || detail.BudgetPerJob != 2_000_000 {
		t.Fatalf("job detail usage %+v budget %d", detail.Usage, detail.BudgetPerJob)
	}
}
