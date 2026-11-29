package usage

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// The fixtures are made up; only the field names follow the CLIs' logs.

func claudeMsg(ts, cwd, session, id, req, model string, in, cw, cr, out int) string {
	return `{"type":"assistant","timestamp":"` + ts + `","cwd":"` + cwd + `","sessionId":"` + session + `","requestId":"` + req +
		`","uuid":"x","isSidechain":false,"message":{"id":"` + id + `","model":"` + model + `","role":"assistant","content":[{"type":"text","text":"hello usage"}],` +
		`"usage":{"input_tokens":` + itoa(in) + `,"cache_creation_input_tokens":` + itoa(cw) + `,"cache_read_input_tokens":` + itoa(cr) + `,"output_tokens":` + itoa(out) +
		`,"server_tool_use":{"web_search_requests":0},"service_tier":"standard","newField":{"a":1}}}}` + "\n"
}

func itoa(n int) string { return strconv.Itoa(n) }

func codexLine(ts, typ, payload string) string {
	return `{"timestamp":"` + ts + `","type":"` + typ + `","payload":` + payload + "}\n"
}

func codexCount(ts string, in, cached, out int) string {
	return codexLine(ts, "event_msg", `{"type":"token_count","info":{"total_token_usage":{"input_tokens":`+itoa(in)+`,"cached_input_tokens":`+itoa(cached)+
		`,"cache_write_input_tokens":0,"output_tokens":`+itoa(out)+`,"reasoning_output_tokens":0,"total_tokens":`+itoa(in+out)+`},"last_token_usage":{}},"rate_limits":null}`)
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendTo(t *testing.T, path, body string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// Make sure the modification time moves even on coarse clocks.
	later := time.Now().Add(time.Duration(len(body)) * time.Millisecond)
	_ = os.Chtimes(path, later, later)
}

type fixture struct {
	t                    *testing.T
	home, claude, codex  string
	jobs                 []state.Job
	now                  time.Time
	repoDir, worktreeDir string
}

func newFixture(t *testing.T) *fixture {
	root := t.TempDir()
	f := &fixture{t: t, home: filepath.Join(root, "gha"), claude: filepath.Join(root, "claude"), codex: filepath.Join(root, "codex"),
		now: time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)}
	f.repoDir = filepath.Join(root, "src", "alpha")
	if err := os.MkdirAll(filepath.Join(f.repoDir, ".git", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.worktreeDir = filepath.Join(root, "src", "beta-1")
	if err := os.MkdirAll(f.worktreeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.jobs = []state.Job{{ID: "beta-1", Repo: "beta", Upstream: "acme/beta", Issue: 1, Worktree: f.worktreeDir}}
	return f
}

func (f *fixture) refresh() (*Index, Stats) {
	f.t.Helper()
	ix, st, err := Refresh(Options{Home: f.home, ClaudeDir: f.claude, CodexDir: f.codex, Jobs: f.jobs, Now: func() time.Time { return f.now }, Loc: time.UTC})
	if err != nil {
		f.t.Fatal(err)
	}
	return ix, st
}

func sum(ix *Index, keep func(Row) bool) agents.Usage {
	var u agents.Usage
	for _, r := range ix.Rows {
		if keep(r) {
			u.Add(r.Usage)
		}
	}
	return u
}

func TestClaudeDedupPartialLinesAndTruncation(t *testing.T) {
	f := newFixture(t)
	proj := filepath.Join(f.claude, "projects", "-src-alpha")
	main := filepath.Join(proj, "s1.jsonl")
	sub := filepath.Join(proj, "s1", "subagents", "agent-1.jsonl")
	resumed := filepath.Join(proj, "s2.jsonl")
	day := "2026-03-09T10:00:00Z"
	body := `{"type":"user","timestamp":"` + day + `","message":{"content":"what does \"usage\" mean for an \"assistant\""}}` + "\n" +
		claudeMsg(day, f.repoDir, "s1", "m1", "r1", "claude-a", 10, 100, 1000, 5) +
		claudeMsg(day, f.repoDir, "s1", "m1", "r1", "claude-a", 10, 100, 1000, 5) + // same message, second content block
		claudeMsg(day, f.repoDir, "s1", "m2", "r2", "claude-a", 1, 0, 50, 16) + // streaming: output grows below
		claudeMsg(day, f.repoDir, "s1", "m2", "r2", "claude-a", 1, 0, 50, 150) +
		"not json at all\n" +
		claudeMsg(day, f.repoDir, "s1", "m3", "r3", "claude-a", 7, 7, 7, 7)[:60] // partial last line
	write(t, main, body)
	write(t, sub, claudeMsg(day, f.repoDir, "s1", "m4", "r4", "claude-h", 2, 0, 0, 3))
	write(t, resumed, claudeMsg(day, f.repoDir, "s2", "m1", "r1", "claude-a", 10, 100, 1000, 5)) // copied into a resumed session
	ix, st := f.refresh()
	got := sum(ix, func(r Row) bool { return r.Provider == Claude })
	want := agents.Usage{Input: 10 + 1 + 2, CacheWrite: 100, CacheRead: 1000 + 50, Output: 5 + 150 + 3}
	if got != want {
		t.Fatalf("claude usage %+v, want %+v", got, want)
	}
	if st.Files != 3 || st.Changed != 3 {
		t.Fatalf("stats %+v", st)
	}
	for _, r := range ix.Rows {
		if r.Project != "alpha" || r.Day != "2026-03-09" || r.Job != "" || r.Session != "" {
			t.Fatalf("row %+v", r)
		}
	}

	// Nothing changed: no file is opened again.
	if _, st := f.refresh(); st.Changed != 0 {
		t.Fatalf("unchanged refresh read %d files", st.Changed)
	}
	// The partial line is completed and counted once.
	appendTo(t, main, claudeMsg(day, f.repoDir, "s1", "m3", "r3", "claude-a", 7, 7, 7, 7)[60:])
	ix, _ = f.refresh()
	got = sum(ix, func(r Row) bool { return r.Provider == Claude })
	want.Add(agents.Usage{Input: 7, CacheWrite: 7, CacheRead: 7, Output: 7})
	if got != want {
		t.Fatalf("after completing the line %+v, want %+v", got, want)
	}

	// Truncated and rewritten: old messages are not counted again, the new
	// one is.
	write(t, main, claudeMsg(day, f.repoDir, "s1", "m1", "r1", "claude-a", 10, 100, 1000, 5)+claudeMsg(day, f.repoDir, "s1", "m9", "r9", "claude-a", 1, 1, 1, 1))
	ix, _ = f.refresh()
	got = sum(ix, func(r Row) bool { return r.Provider == Claude })
	want.Add(agents.Usage{Input: 1, CacheWrite: 1, CacheRead: 1, Output: 1})
	if got != want {
		t.Fatalf("after truncation %+v, want %+v", got, want)
	}

	// A deleted log keeps what it counted.
	os.Remove(sub)
	ix, _ = f.refresh()
	if got := sum(ix, func(r Row) bool { return r.Provider == Claude }); got != want {
		t.Fatalf("after delete %+v, want %+v", got, want)
	}
	if _, ok := ix.Files[pathKey(sub)]; ok {
		t.Fatal("deleted file keeps its read state")
	}
}

func TestCodexCumulativeTotalsAndRotation(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.codex, "sessions", "2026", "03", "09", "rollout-a.jsonl")
	body := codexLine("2026-03-09T23:00:00Z", "session_meta", `{"id":"sess-a","cwd":"`+f.worktreeDir+`","base_instructions":{"text":"secret prompt"},"source":"exec"}`) +
		codexLine("2026-03-09T23:00:01Z", "turn_context", `{"cwd":"`+f.worktreeDir+`","model":"gpt-x","approval_policy":"never"}`) +
		codexLine("2026-03-09T23:00:02Z", "event_msg", `{"type":"token_count","info":null}`) +
		codexCount("2026-03-09T23:10:00Z", 1000, 400, 50) +
		codexLine("2026-03-09T23:10:00Z", "token_usage_record", `{"usage":{"input_tokens":1000,"output_tokens":50}}`) +
		codexCount("2026-03-09T23:20:00Z", 1000, 400, 50) + // repeated total: nothing new
		codexCount("2026-03-10T00:30:00Z", 3000, 2000, 80)
	write(t, path, body)
	ix, _ := f.refresh()
	day1 := sum(ix, func(r Row) bool { return r.Day == "2026-03-09" })
	day2 := sum(ix, func(r Row) bool { return r.Day == "2026-03-10" })
	if day1 != (agents.Usage{Input: 600, CacheRead: 400, Output: 50}) || day2 != (agents.Usage{Input: 400, CacheRead: 1600, Output: 30}) {
		t.Fatalf("day1 %+v day2 %+v", day1, day2)
	}
	for _, r := range ix.Rows {
		if r.Model != "gpt-x" || r.Job != "beta-1" || r.Project != "acme/beta" || r.Session != agents.SessionHash("sess-a") {
			t.Fatalf("row %+v", r)
		}
	}

	// The same session copied to another path (archived) counts nothing new.
	write(t, filepath.Join(f.codex, "archived_sessions", "rollout-a.jsonl"), body)
	ix, _ = f.refresh()
	if got := sum(ix, func(Row) bool { return true }); got.Total() != 3080 {
		t.Fatalf("copy counted again: %+v", got)
	}

	// The file is replaced by another session (rotation): it is read from
	// the start, and only the new session counts.
	write(t, path, codexLine("2026-03-10T01:00:00Z", "session_meta", `{"id":"sess-b","cwd":"`+f.repoDir+`"}`)+
		codexLine("2026-03-10T01:00:01Z", "turn_context", `{"model":"gpt-y"}`)+
		codexCount("2026-03-10T01:05:00Z", 2000, 0, 100)+
		strings.Repeat(" ", 300)+"\n")
	ix, _ = f.refresh()
	if got := sum(ix, func(r Row) bool { return r.Model == "gpt-y" }); got != (agents.Usage{Input: 2000, Output: 100}) {
		t.Fatalf("rotated session %+v", got)
	}
	if got := sum(ix, func(r Row) bool { return r.Model == "gpt-y" && r.Project == "alpha" && r.Job == "" }); got.Total() != 2100 {
		t.Fatal("rotated session attributed wrongly")
	}
	data, _ := os.ReadFile(indexPath(f.home))
	if strings.Contains(string(data), "secret prompt") || strings.Contains(string(data), "sess-a") || strings.Contains(string(data), "hello usage") {
		t.Fatal("index stores text or raw session IDs")
	}
}

func TestOverlongLinesAreSkippedWholly(t *testing.T) {
	f := newFixture(t)
	old := maxLine
	maxLine = 1000
	t.Cleanup(func() { maxLine = old })
	p := filepath.Join(f.claude, "projects", "p", "s.jsonl")
	long := `{"type":"user","text":"` + strings.Repeat("x", 300<<10) + `"}` + "\n"
	write(t, p, long)
	ix, st := f.refresh()
	if st.Bytes != int64(len(long)) || len(ix.Rows) != 0 {
		t.Fatalf("read %d of %d bytes, rows %d", st.Bytes, len(long), len(ix.Rows))
	}
	appendTo(t, p, claudeMsg("2026-03-10T10:00:00Z", f.repoDir, "s", "m", "r", "c", 1, 2, 3, 4))
	ix, _ = f.refresh()
	if got := sum(ix, func(Row) bool { return true }); got.Total() != 10 {
		t.Fatalf("after the long line %+v", got)
	}
	data, _ := os.ReadFile(indexPath(f.home))
	if strings.Contains(string(data), "s.jsonl") || strings.Contains(string(data), f.claude) {
		t.Fatal("index stores log paths")
	}
}

func TestMinAgeSkipsTheScan(t *testing.T) {
	f := newFixture(t)
	f.refresh()
	write(t, filepath.Join(f.claude, "projects", "p", "s.jsonl"), claudeMsg("2026-03-10T10:00:00Z", f.repoDir, "s", "m", "r", "c", 1, 1, 1, 1))
	opt := Options{Home: f.home, ClaudeDir: f.claude, CodexDir: f.codex, MinAge: time.Minute, Now: func() time.Time { return f.now.Add(10 * time.Second) }, Loc: time.UTC}
	if _, st, _ := Refresh(opt); st.Scanned {
		t.Fatal("scanned within MinAge")
	}
	opt.Now = func() time.Time { return f.now.Add(2 * time.Minute) }
	if ix, st, _ := Refresh(opt); !st.Scanned || len(ix.Rows) != 1 {
		t.Fatalf("scan after MinAge: %+v rows %d", st, len(ix.Rows))
	}
}

func TestBuildCombinesLogsAndOwnCalls(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 3, 10, 15, 0, 0, 0, time.UTC)
	ix := newIndex()
	ix.add(Row{Day: "2026-03-10", Provider: Claude, Model: "claude-a", Project: "alpha", Usage: agents.Usage{Input: 100, Output: 100}})
	ix.add(Row{Day: "2026-03-04", Provider: Codex, Model: "gpt-x", Project: "alpha", Usage: agents.Usage{Input: 1000}})
	ix.add(Row{Day: "2026-01-01", Provider: Codex, Model: "gpt-x", Project: "old", Usage: agents.Usage{Input: 5}})
	// A codex review session the job recorded, and a person's own session
	// in the same worktree.
	ix.add(Row{Day: "2026-03-10", Provider: Codex, Model: "gpt-x", Project: "acme/beta", Job: "beta-1", Session: "rev1", Usage: agents.Usage{Input: 300}})
	ix.add(Row{Day: "2026-03-10", Provider: Claude, Model: "claude-a", Project: "acme/beta", Job: "beta-1", Session: "mine", Usage: agents.Usage{Input: 40}})
	jobs := []state.Job{{ID: "beta-1", Repo: "beta", Upstream: "acme/beta", Issue: 1, Worktree: f.worktreeDir, Attempts: []state.Attempt{
		{Role: "implement", Agent: "claude:claude-a@high", At: now.Add(-time.Hour), Usage: &agents.Usage{Input: 10, Output: 10}},
		{Role: "review", Agent: "codex:gpt-x", At: now.Add(-time.Hour), Usage: &agents.Usage{Input: 300}, Session: "rev1"},
		{Role: "triage", Agent: "codex:gpt-x", At: now.AddDate(0, 0, -1), Usage: &agents.Usage{Input: 7}},
		{Role: "triage", Agent: "codex:gpt-x", At: now, OK: false},
	}}}
	rep := Build(BuildInput{Index: ix, Jobs: jobs, Budget: config.Budget{PerJobTokens: 400, PerDayTokens: 350, PerRepoDayTokens: 1000}, Days: 7, Now: now, Loc: time.UTC})
	// Today: 200 + 300 + 40 logged, plus the 20-token claude call that left
	// no log; the review is not counted twice.
	if got := rep.Totals.Today.Total(); got != 560 {
		t.Fatalf("today %d", got)
	}
	if got := rep.Totals.Week.Total(); got != 560+1000+7 {
		t.Fatalf("week %d", got)
	}
	if len(rep.Calendar) != CalendarDays || rep.Calendar[CalendarDays-1].Day != "2026-03-10" || rep.Calendar[CalendarDays-1].Own != 320 {
		t.Fatalf("calendar end %+v", rep.Calendar[len(rep.Calendar)-1])
	}
	if len(rep.Jobs) != 1 || rep.Jobs[0].Own.Total() != 327 || rep.Jobs[0].Logged.Total() != 40 || rep.Jobs[0].Calls != 3 || rep.Jobs[0].AllTime != 327 {
		t.Fatalf("jobs %+v", rep.Jobs)
	}
	if rep.Budget.Today != 320 || rep.Budget.State != "near" || len(rep.Budget.Repos) != 1 || rep.Budget.Repos[0].State != "ok" {
		t.Fatalf("budget %+v", rep.Budget)
	}
	for _, p := range rep.Projects {
		if p.Name == "old" {
			t.Fatal("a row outside the window is in By project")
		}
	}
	if rep.Models[0].Name != "gpt-x" || rep.Models[0].Total != 1307 {
		t.Fatalf("models %+v", rep.Models)
	}
	if len(rep.Daily) != 7 || rep.Daily[6].Day != "2026-03-10" {
		t.Fatalf("daily %+v", rep.Daily)
	}

	// A review whose session the index has not read yet counts from the
	// job file.
	jobs[0].Attempts = append(jobs[0].Attempts, state.Attempt{Role: "review", Agent: "codex:gpt-x", At: now, Usage: &agents.Usage{Input: 1000}, Session: "rev2"})
	rep = Build(BuildInput{Index: ix, Jobs: jobs, Days: 7, Now: now, Loc: time.UTC})
	if got := rep.Totals.Today.Total(); got != 1560 {
		t.Fatalf("today with an unindexed review %d", got)
	}
	// The index read part of a review (a refresh while it ran): only the
	// rest counts from the job file.
	ix.add(Row{Day: "2026-03-10", Provider: Codex, Model: "gpt-x", Project: "acme/beta", Job: "beta-1", Session: "rev2", Usage: agents.Usage{Input: 400}})
	rep = Build(BuildInput{Index: ix, Jobs: jobs, Days: 7, Now: now, Loc: time.UTC})
	if got := rep.Totals.Today.Total(); got != 1560 {
		t.Fatalf("today with a partly indexed review %d", got)
	}
	// A claude call with a helper model is split by model.
	jobs[0].Attempts = append(jobs[0].Attempts, state.Attempt{Role: "triage", Agent: "claude:claude-a", At: now, Usage: &agents.Usage{Output: 30},
		ByModel: map[string]agents.Usage{"claude-a": {Output: 20}, "claude-helper": {Output: 10}}})
	rep = Build(BuildInput{Index: ix, Jobs: jobs, Days: 7, Now: now, Loc: time.UTC, Unreadable: 1, Budget: config.Budget{PerDayTokens: 1}})
	var helper int64
	for _, m := range rep.Models {
		if m.Name == "claude-helper" {
			helper = m.Total
		}
	}
	if helper != 10 || rep.Budget.State != "unknown" || len(rep.Stats.Errors) != 1 {
		t.Fatalf("helper %d state %s errors %v", helper, rep.Budget.State, rep.Stats.Errors)
	}
}

func TestOwnDayAndShort(t *testing.T) {
	now := time.Date(2026, 3, 10, 1, 0, 0, 0, time.UTC)
	jobs := []state.Job{
		{ID: "a", Repo: "r1", Attempts: []state.Attempt{{At: now, Usage: &agents.Usage{Input: 5, CacheRead: 5}}, {At: now.Add(-2 * time.Hour), Usage: &agents.Usage{Output: 100}}}},
		{ID: "b", Repo: "r2", Attempts: []state.Attempt{{At: now, Usage: &agents.Usage{Output: 3}}}},
	}
	d := OwnDay(jobs, now, config.Budget{CountCacheReads: true})
	if d.Total != 13 || d.Repos["r1"] != 10 || d.Repos["r2"] != 3 {
		t.Fatalf("own day %+v", d)
	}
	// By default cache reads do not count against budgets.
	if d := OwnDay(jobs, now, config.Budget{}); d.Total != 8 || d.Repos["r1"] != 5 {
		t.Fatalf("own day without cache reads %+v", d)
	}
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1K", 12345: "12.3K", 2_000_000: "2M", 3_300_000_000: "3.3B"} {
		if got := Short(n); got != want {
			t.Fatalf("Short(%d) = %s, want %s", n, got, want)
		}
	}
}

func TestBuildOwnScopeCountsOnlyOwnCalls(t *testing.T) {
	now := time.Date(2026, 3, 10, 15, 0, 0, 0, time.UTC)
	ix := newIndex()
	// A person's session elsewhere, one in the job worktree, and the review
	// session the job recorded.
	ix.add(Row{Day: "2026-03-10", Provider: Claude, Model: "claude-a", Project: "alpha", Usage: agents.Usage{Input: 5000}})
	ix.add(Row{Day: "2026-03-10", Provider: Claude, Model: "claude-a", Project: "acme/beta", Job: "beta-1", Session: "mine", Usage: agents.Usage{Input: 40}})
	ix.add(Row{Day: "2026-03-10", Provider: Codex, Model: "gpt-x", Project: "acme/beta", Job: "beta-1", Session: "rev1", Usage: agents.Usage{Input: 300}})
	jobs := []state.Job{
		{ID: "beta-1", Repo: "beta", Upstream: "acme/beta", Issue: 1, Attempts: []state.Attempt{
			{Role: "implement", Agent: "claude:claude-a@high", At: now.Add(-time.Hour), Usage: &agents.Usage{Input: 10, Output: 10}},
			{Role: "review", Agent: "codex:gpt-x", At: now.Add(-time.Hour), Usage: &agents.Usage{Input: 300}, Session: "rev1"},
			{Role: "triage", Agent: "codex:gpt-x", At: now.AddDate(0, 0, -2), Usage: &agents.Usage{Output: 7}},
		}},
		{ID: "gamma-2", Repo: "gamma", Issue: 2, Attempts: []state.Attempt{
			{Role: "triage", Agent: "claude:claude-a", At: now.AddDate(0, 0, -40), Usage: &agents.Usage{Input: 9}},
		}},
	}
	in := BuildInput{Index: ix, Jobs: jobs, Days: 7, Now: now, Loc: time.UTC, Scope: ScopeOwn}
	rep := Build(in)
	if rep.Scope != ScopeOwn || rep.Totals.Today.Total() != 320 || rep.Totals.Week.Total() != 327 || rep.Totals.Month.Total() != 327 {
		t.Fatalf("totals %+v", rep.Totals)
	}
	if rep.Totals != rep.Own {
		t.Fatalf("own scope totals %+v differ from own %+v", rep.Totals, rep.Own)
	}
	last := rep.Calendar[CalendarDays-1]
	if last.Total != 320 || last.Own != 320 || last.Usage.Input != 310 || rep.Daily[4].Total != 7 || rep.Daily[4].Own != 7 {
		t.Fatalf("days %+v %+v", last, rep.Daily[4])
	}
	if len(rep.Providers) != 2 || rep.Providers[0].Key != Codex || rep.Providers[0].Total != 307 || rep.Providers[1].Total != 20 {
		t.Fatalf("providers %+v", rep.Providers)
	}
	if len(rep.Models) != 2 || rep.Models[0].Name != "gpt-x" || rep.Models[1].Name != "claude-a" || rep.Models[1].Total != 20 {
		t.Fatalf("models %+v", rep.Models)
	}
	// Projects are the jobs' repositories; gamma's call is outside the window.
	if len(rep.Projects) != 1 || rep.Projects[0].Name != "acme/beta" || rep.Projects[0].Total != 327 {
		t.Fatalf("projects %+v", rep.Projects)
	}
	if len(rep.Jobs) != 1 || rep.Jobs[0].Own.Total() != 327 || !rep.Jobs[0].Logged.IsZero() || rep.Jobs[0].Total != 327 || rep.Jobs[0].Calls != 3 {
		t.Fatalf("jobs %+v", rep.Jobs)
	}
	// The machine-wide report of the same input keeps the sessions.
	in.Scope = ScopeAll
	if all := Build(in); all.Scope != "" || all.Totals.Today.Total() != 5360 || len(all.Projects) != 2 {
		t.Fatalf("all scope %q %+v %+v", all.Scope, all.Totals.Today, all.Projects)
	}
	if !ValidScope("all") || !ValidScope("own") || ValidScope("") || ValidScope("mine") {
		t.Fatal("ValidScope")
	}
}
