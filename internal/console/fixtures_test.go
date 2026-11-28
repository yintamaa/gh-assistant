package console

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// fixtureConfig binds three made-up repositories.
const fixtureConfig = `{
  "agents": {
    "triage": "codex:gpt-fast@low",
    "implement": "claude:opus@high,codex:gpt-large@high",
    "review": "codex:gpt-large@xhigh",
    "reply": "claude:sonnet"
  },
  "workdir": "~/src",
  "limits": {"activeClaimsPerRepo": 2, "reviewRounds": 6},
  "gates": {"babysit": "confirm"},
  "watch": {"scanSeconds": 90, "graceSeconds": 60, "babysitSeconds": 3600},
  "repos": ["widgets", "gizmo-cli", "telemetry-sdk"],
  "profiles": {
    "widgets": {"upstream": "example-org/widgets", "claim": {"mode": "comment", "template": "Claim: {{.Summary}}\nPlan: {{.Plan}}\nETA: {{.ETA}}", "renewHours": 20, "staleTakeoverHours": 48},
      "verify": ["make lint", "make test"], "scan": {"paths": ["src/render", "src/layout"], "keywords": ["layout", "overflow"]}},
    "gizmo-cli": {"upstream": "example-org/gizmo-cli", "verify": ["go test ./..."], "scan": {"keywords": ["flag", "completion"]}},
    "telemetry-sdk": {"upstream": "acme-labs/telemetry-sdk", "claim": {"mode": "optional", "template": "I'd like to work on this: {{.Plan}}"},
      "update": "merge", "verify": ["npm test"], "labels": {"needs": ["needs-review"], "canAdd": false}}
  }
}
`

func execs() map[string]agents.Execution {
	return map[string]agents.Execution{
		"triage":    {Provider: "codex", Model: "gpt-fast", Effort: "low", Command: "/usr/local/bin/codex"},
		"implement": {Provider: "claude", Model: "opus", Effort: "high", Command: "/usr/local/bin/claude"},
		"review":    {Provider: "codex", Model: "gpt-large", Effort: "xhigh", Command: "/usr/local/bin/codex"},
		"reply":     {Provider: "claude", Model: "sonnet", Command: "/usr/local/bin/claude"},
	}
}

// seedFixtures writes a realistic data directory: config, jobs at every
// stage, agent logs and a watch status.
func seedFixtures(t testing.TB, home string, now time.Time) {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(fixtureConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	store := state.Store{Dir: home}
	ago := func(d time.Duration) time.Time { return now.Add(-d).UTC() }
	job := func(repo, upstream string, issue int, title, stage, status string) *state.Job {
		return &state.Job{ID: state.JobID(repo, issue), Repo: repo, Upstream: upstream, Issue: issue, Title: title, Stage: stage, Status: status,
			Executions: execs(), Branch: fmt.Sprintf("fix/%d-%s", issue, "change"), Worktree: fmt.Sprintf("/work/%s-%d", repo, issue)}
	}
	note := func(j *state.Job, at time.Time, stage, msg string) {
		j.Events = append(j.Events, state.Event{At: at, Stage: stage, Message: msg})
	}
	triage := &state.Triage{Fit: true, Reason: "Small, well-described layout bug with a clear reproduction.", Location: []string{"src/layout/grid.ts"}, Size: "S",
		Plan: "Add a failing test for nested grids, then clamp the column span.", ETA: "1 day"}
	var jobs []*state.Job

	// Waiting at the claim gate.
	j := job("widgets", "example-org/widgets", 412, "Grid overflows when a nested column spans more than its parent", "claim", state.StatusWaiting)
	j.Triage = triage
	note(j, ago(26*time.Minute), "triage", "queued with 4 pinned roles")
	note(j, ago(24*time.Minute), "triage", "fit (S): Small, well-described layout bug with a clear reproduction.")
	j.Gate = &state.Gate{Stage: "claim", Kind: state.GateIssueComment, Target: "example-org/widgets#412",
		Summary:    "post this claim comment on example-org/widgets#412:",
		Body:       "Claim: Grid overflows when a nested column spans more than its parent\nPlan: Add a failing test for nested grids, then clamp the column span.\nETA: 1 day",
		PreparedAt: ago(24 * time.Minute)}
	j.Reason = "waiting for confirmation of claim (re-run with --yes to approve)"
	note(j, ago(24*time.Minute), "claim", "waiting: "+j.Reason)
	j.Attempts = []state.Attempt{{Role: "triage", Agent: "codex:gpt-fast@low", At: ago(25 * time.Minute), OK: true, LogRef: "20261129T081500-triage-1.log"}}
	jobs = append(jobs, j)
	writeLog(t, home, j.ID, "20261129T081500-triage-1.log", "$ codex exec --sandbox read-only --model gpt-fast\nReading src/layout/grid.ts\nReading test/grid.test.ts\n{\"fit\":true,\"size\":\"S\",\"eta\":\"1 day\"}\n")

	// Waiting at the submit gate with the PR text.
	j = job("widgets", "example-org/widgets", 398, "Tooltip flickers on hover inside scroll containers", "submit", state.StatusWaiting)
	j.Triage = &state.Triage{Fit: true, Reason: "Reproducible and isolated to the tooltip positioner.", Size: "S", Plan: "Debounce position updates during scroll.", ETA: "1 day"}
	j.Claim = &state.ClaimState{URL: "https://github.com/example-org/widgets/issues/398#issuecomment-1001", PostedAt: ago(5 * time.Hour)}
	j.ClaimText = "Claim: Tooltip flickers on hover inside scroll containers"
	j.Intents = []state.Intent{{ID: "claim", Kind: "issue-comment", Target: "example-org/widgets#398", State: state.IntentDone,
		Receipt: "https://github.com/example-org/widgets/issues/398#issuecomment-1001", CreatedAt: ago(5 * time.Hour), DoneAt: ago(5*time.Hour - 3*time.Second)}}
	j.Rounds = 2
	j.HeadSHA, j.ReviewedSHA = "", "9f3c2a1b7d4e"
	j.Findings = []state.Finding{{Severity: "P3", Title: "Consider naming the debounce interval", File: "src/tooltip/position.ts", Line: 41, Detail: "A named constant would make the 16 ms choice clearer."}}
	note(j, ago(5*time.Hour), "claim", "issue-comment example-org/widgets#398 confirmed: https://github.com/example-org/widgets/issues/398#issuecomment-1001")
	note(j, ago(4*time.Hour), "implement", "verify passed (make lint, make test)")
	note(j, ago(3*time.Hour), "review", "round 1: 2 findings, back to implement")
	note(j, ago(2*time.Hour), "review", "clean (1 non-blocking notes)")
	j.Gate = &state.Gate{Stage: "submit", Kind: state.GatePRCreate, Target: "example-org/widgets",
		Summary:    "merge origin/main, re-run verify, push fix/398-change to fork and open a PR on example-org/widgets with this title and description:",
		Title:      "fix(tooltip): debounce position updates while scrolling",
		Body:       "## Summary\n\nTooltips inside scroll containers recomputed their position on every scroll event and on hover, which made them flicker.\nPosition updates are now batched per animation frame.\n\n## Testing\n\n- Added `tooltip keeps a stable position while the container scrolls`\n- `make lint`, `make test`\n\nFixes #398",
		PreparedAt: ago(90 * time.Minute)}
	j.Reason = "waiting for confirmation of submit (re-run with --yes to approve)"
	j.Attempts = []state.Attempt{
		{Role: "implement", Agent: "claude:opus@high", At: ago(4 * time.Hour), OK: true, LogRef: "20261129T040000-implement-1.log"},
		{Role: "review", Agent: "codex:gpt-large@xhigh", At: ago(3 * time.Hour), OK: true, LogRef: "20261129T050000-review-2.log"},
		{Role: "reply", Agent: "claude:sonnet", At: ago(90 * time.Minute), OK: true, LogRef: "20261129T063000-reply-3.log"},
	}
	jobs = append(jobs, j)
	writeLog(t, home, j.ID, "20261129T040000-implement-1.log", "$ claude -p --model opus\nEditing src/tooltip/position.ts\nAdded test/tooltip.test.ts\n")
	writeLog(t, home, j.ID, "20261129T041000-verify-1.log", "$ make lint\neslint src test\n0 problems\n")
	writeLog(t, home, j.ID, "20261129T041100-verify-2.log", "$ make test\n  tooltip keeps a stable position while the container scrolls ... ok\n  148 passed, 0 failed\n")
	writeLog(t, home, j.ID, "20261129T050000-review-2.log", "$ codex review --base origin/main\n- [P1] position.ts:52 the frame callback is not cancelled on unmount\n- [P2] missing test for nested scroll parents\n")

	// Babysitting with a drafted reply waiting.
	j = job("gizmo-cli", "example-org/gizmo-cli", 77, "Shell completion misses subcommand aliases", "babysit", state.StatusWaiting)
	j.PR, j.PRURL = 81, "https://github.com/example-org/gizmo-cli/pull/81"
	j.Babysit = &state.BabysitState{LastCheck: ago(40 * time.Minute), PR: &state.PRSummary{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED", ChecksPassed: 7, ChecksPending: 1, ChecksRead: true, CheckedAt: ago(40 * time.Minute)}}
	j.Intents = []state.Intent{
		{ID: "push-4b1e9c0d2a77", Kind: "push", Target: "fork:fix/77-change", Expect: "4b1e9c0d2a77", State: state.IntentDone, Receipt: "4b1e9c0d2a77", CreatedAt: ago(26 * time.Hour), DoneAt: ago(26 * time.Hour)},
		{ID: "pr-create", Kind: "pr-create", Target: "example-org/gizmo-cli fork-owner:fix/77-change", State: state.IntentDone, Receipt: "81 https://github.com/example-org/gizmo-cli/pull/81", CreatedAt: ago(26 * time.Hour), DoneAt: ago(26 * time.Hour)},
	}
	j.Gate = &state.Gate{Stage: "babysit", Kind: state.GatePRComment, Target: "example-org/gizmo-cli#81", Intent: "reply-comment-9001-1a2b3c4d", Keys: []string{"comment:9001"},
		Summary:    "post this reply on PR #81 (it answers 1 new comment(s)):",
		Body:       "Thanks for the review. Aliases are resolved through the same table the parser uses, so `gizmo rm` and `gizmo remove` complete identically; the new test covers both.",
		PreparedAt: ago(38 * time.Minute)}
	j.Reason = "waiting for confirmation of babysit reply (re-run with --yes to approve)"
	note(j, ago(26*time.Hour), "submit", "pr-create example-org/gizmo-cli confirmed: 81 https://github.com/example-org/gizmo-cli/pull/81")
	note(j, ago(40*time.Minute), "babysit", "1 new comment from a maintainer")
	jobs = append(jobs, j)

	// Babysitting, CI failing.
	j = job("telemetry-sdk", "acme-labs/telemetry-sdk", 1530, "Exporter drops spans when the batch exceeds the payload limit", "babysit", state.StatusActive)
	j.PR, j.PRURL = 1544, "https://github.com/acme-labs/telemetry-sdk/pull/1544"
	j.Babysit = &state.BabysitState{LastCheck: ago(12 * time.Minute), PR: &state.PRSummary{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", ChecksPassed: 11, ChecksFailed: 1, ChecksRead: true, CheckedAt: ago(12 * time.Minute)}}
	note(j, ago(12*time.Minute), "babysit", "check e2e (node 20) fails only on this branch: asking implement to fix")
	jobs = append(jobs, j)

	// Implementing.
	j = job("gizmo-cli", "example-org/gizmo-cli", 92, "`--output json` ignores the --fields flag", "implement", state.StatusActive)
	j.Triage = &state.Triage{Fit: true, Reason: "The JSON printer bypasses the field filter.", Size: "S", Plan: "Route JSON output through the field filter.", ETA: "half a day"}
	j.Rounds = 1
	note(j, ago(40*time.Minute), "worktree", "worktree ready on fix/92-change")
	note(j, ago(8*time.Minute), "review", "round 1: 1 findings, back to implement")
	jobs = append(jobs, j)

	// Review, round 3.
	j = job("widgets", "example-org/widgets", 405, "Dark theme tokens are not applied to the date picker", "review", state.StatusActive)
	j.Rounds = 2
	j.Findings = []state.Finding{
		{Severity: "P1", Title: "Focus ring colour still reads the light token", File: "src/datepicker/theme.ts", Line: 88, Detail: "`--focus` falls back to the light palette when the picker is portalled."},
		{Severity: "P2", Title: "No test for the portalled picker", File: "test/datepicker.test.ts"},
	}
	note(j, ago(50*time.Minute), "review", "round 2: 2 findings, back to implement")
	jobs = append(jobs, j)

	// Blocked: needs a human.
	j = job("telemetry-sdk", "acme-labs/telemetry-sdk", 1502, "Retry policy ignores Retry-After on 429", "babysit", state.StatusBlocked)
	j.PR, j.PRURL = 1511, "https://github.com/acme-labs/telemetry-sdk/pull/1511"
	j.Reason = "review comments need a human: the maintainer asks to split the change into two PRs"
	note(j, ago(3*time.Hour), "babysit", "blocked: "+j.Reason)
	j.Babysit = &state.BabysitState{PR: &state.PRSummary{State: "OPEN", Mergeable: "CONFLICTING", ReviewDecision: "CHANGES_REQUESTED", ChecksPassed: 9, ChecksRead: true, CheckedAt: ago(3 * time.Hour)}}
	jobs = append(jobs, j)

	// Triage.
	j = job("widgets", "example-org/widgets", 419, "Virtualized list loses scroll position after resize", "triage", state.StatusActive)
	note(j, ago(2*time.Minute), "triage", "queued with 4 pinned roles")
	jobs = append(jobs, j)

	// Done and stopped.
	j = job("gizmo-cli", "example-org/gizmo-cli", 64, "Config file path is not expanded on Windows", "done", state.StatusDone)
	j.PR, j.PRURL, j.Outcome = 70, "https://github.com/example-org/gizmo-cli/pull/70", "merged"
	j.Babysit = &state.BabysitState{PR: &state.PRSummary{State: "MERGED", ChecksPassed: 8, ChecksRead: true, CheckedAt: ago(30 * time.Hour)}}
	note(j, ago(30*time.Hour), "babysit", "PR #70 merged; worktree removed")
	jobs = append(jobs, j)
	j = job("widgets", "example-org/widgets", 377, "Support RTL in the breadcrumb component", "triage", state.StatusDiscarded)
	j.Reason = "triage: needs a design decision on mirrored icons first"
	note(j, ago(3*time.Hour), "triage", "not a fit: needs a design decision on mirrored icons first")
	jobs = append(jobs, j)

	// Open pull requests waiting on maintainers.
	j = job("telemetry-sdk", "acme-labs/telemetry-sdk", 1561, "Span links are dropped when the parent context is remote", "babysit", state.StatusActive)
	j.PR, j.PRURL = 1566, "https://github.com/acme-labs/telemetry-sdk/pull/1566"
	j.Babysit = &state.BabysitState{LastCheck: ago(25 * time.Minute), PR: &state.PRSummary{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "REVIEW_REQUIRED", ChecksPassed: 12, ChecksRead: true, CheckedAt: ago(25 * time.Minute)}}
	note(j, ago(25*time.Minute), "babysit", "no new comments; checks 12/12 passed")
	jobs = append(jobs, j)
	j = job("gizmo-cli", "example-org/gizmo-cli", 88, "Respect NO_COLOR in the progress bar", "babysit", state.StatusActive)
	j.PR, j.PRURL = 90, "https://github.com/example-org/gizmo-cli/pull/90"
	j.Babysit = &state.BabysitState{LastCheck: ago(50 * time.Minute), PR: &state.PRSummary{State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED", ChecksPassed: 6, ChecksRead: true, CheckedAt: ago(50 * time.Minute)}}
	note(j, ago(50*time.Minute), "babysit", "approved by a maintainer; waiting for merge")
	jobs = append(jobs, j)

	for i, j := range jobs {
		if j.Status == state.StatusWaiting && j.Gate != nil {
			j.Gate.PreparedAt = j.Gate.PreparedAt.Truncate(time.Second)
		}
		at := ago(time.Duration(i*17+3) * time.Minute)
		if err := store.Save(j, at); err != nil {
			t.Fatal(err)
		}
		j.CreatedAt = at.Add(-time.Duration(i+2) * time.Hour)
		if err := store.Save(j, at); err != nil {
			t.Fatal(err)
		}
	}

	ws := state.WatchStatus{PID: 4242, StartedAt: ago(3 * time.Hour), HeartbeatAt: now.Add(-5 * time.Second).UTC(), Repos: []string{"widgets", "gizmo-cli", "telemetry-sdk"},
		ScanSeconds: 90, BabysitSeconds: 3600, LastScan: ago(70 * time.Second), LastBabysit: ago(12 * time.Minute),
		Candidates: []state.WatchCandidate{
			{Repo: "widgets", Number: 423, Title: "Popover arrow misaligned in RTL layouts", Score: 6, Action: "reported"},
			{Repo: "widgets", Number: 419, Title: "Virtualized list loses scroll position after resize", Score: 5, Job: "widgets-419"},
			{Repo: "widgets", Number: 421, Title: "Proposal: new theming API", Score: 0, Excluded: []string{"RFC/design discussion"}},
			{Repo: "widgets", Number: 416, Title: "Select menu clips inside dialogs", Score: 3, Excluded: []string{"claimed by another contributor 2h ago"}},
			{Repo: "gizmo-cli", Number: 95, Title: "Add --quiet to the sync command", Score: 4, Seen: true},
			{Repo: "gizmo-cli", Number: 94, Title: "Crash on empty config file", Score: 2, Excluded: []string{"linked open PR #96"}},
			{Repo: "telemetry-sdk", Number: 1551, Title: "Histogram buckets are not configurable per view", Score: 1, Excluded: []string{"waiting for the reporter (label needs-info)"}},
		}}
	if err := store.SaveWatch(ws); err != nil {
		t.Fatal(err)
	}
}

func writeLog(t testing.TB, home, id, name, text string) {
	t.Helper()
	dir := filepath.Join(home, "logs", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestWriteFixtures seeds GHA_CONSOLE_FIXTURES with the fixture data
// directory, for looking at the console by hand:
//
//	GHA_CONSOLE_FIXTURES=/tmp/gha-demo go test ./internal/console -run TestWriteFixtures
//	GH_ASSISTANT_HOME=/tmp/gha-demo gh-assistant serve
//
// With GHA_USAGE_FIXTURES=/tmp/gha-logs it also gives the jobs' agent calls
// token usage and writes made-up Claude Code and Codex session logs under
// /tmp/gha-logs/claude and /tmp/gha-logs/codex (point CLAUDE_CONFIG_DIR and
// CODEX_HOME there) for the Usage page.
func TestWriteFixtures(t *testing.T) {
	dir := os.Getenv("GHA_CONSOLE_FIXTURES")
	if dir == "" {
		t.Skip("set GHA_CONSOLE_FIXTURES to write the fixtures")
	}
	seedFixtures(t, dir, time.Now())
	if logs := os.Getenv("GHA_USAGE_FIXTURES"); logs != "" {
		seedUsage(t, dir, logs, time.Now())
	}
	data, _ := json.Marshal(map[string]string{"home": dir})
	t.Log(string(data))
}

// seedUsage adds token usage to the fixture jobs' agent calls and writes
// twelve weeks of made-up session logs.
func seedUsage(t testing.TB, home, logs string, now time.Time) {
	t.Helper()
	store := state.Store{Dir: home}
	jobs, _ := store.List()
	seed := uint64(7)
	rnd := func(n int64) int64 {
		seed = seed*6364136223846793005 + 1442695040888963407
		return int64((seed >> 33) % uint64(n))
	}
	for i := range jobs {
		j := &jobs[i]
		for k := range j.Attempts {
			if !j.Attempts[k].OK {
				continue
			}
			j.Attempts[k].Usage = &agents.Usage{Input: 4000 + rnd(9000), CacheWrite: 20000 + rnd(60000), CacheRead: 150000 + rnd(500000), Output: 3000 + rnd(12000)}
		}
		if err := store.Save(j, j.UpdatedAt); err != nil {
			t.Fatal(err)
		}
	}
	projects := []string{"widgets", "gizmo-cli", "notes", "dotfiles", "telemetry-sdk"}
	write := func(path, body string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for d := 83; d >= 0; d-- {
		day := now.AddDate(0, 0, -d)
		if day.Weekday() == time.Sunday && rnd(3) > 0 {
			continue
		}
		var claude strings.Builder
		sessions := 1 + rnd(4)
		for s := int64(0); s < sessions; s++ {
			cwd := filepath.Join("/work", projects[rnd(int64(len(projects)))])
			msgs := 10 + rnd(60)
			for m := int64(0); m < msgs; m++ {
				at := time.Date(day.Year(), day.Month(), day.Day(), 9+int(rnd(10)), int(rnd(60)), 0, 0, time.Local)
				if at.After(now) {
					at = now.Add(-time.Duration(m+1) * time.Minute)
				}
				model := "claude-opus-demo"
				if rnd(8) == 0 {
					model = "claude-haiku-demo"
				}
				fmt.Fprintf(&claude, `{"type":"assistant","timestamp":%q,"cwd":%q,"sessionId":"demo-%d-%d","requestId":"req-%d-%d-%d","message":{"id":"msg-%d-%d-%d","model":%q,"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d}}}`+"\n",
					at.UTC().Format(time.RFC3339), cwd, d, s, d, s, m, d, s, m, model, 2+rnd(20), 500+rnd(6000), 20000+rnd(90000), 50+rnd(1500))
			}
		}
		write(filepath.Join(logs, "claude", "projects", "-work-demo", fmt.Sprintf("day-%02d.jsonl", d)), claude.String())
		if rnd(3) == 0 {
			continue
		}
		at := time.Date(day.Year(), day.Month(), day.Day(), 14, 0, 0, 0, time.Local)
		if at.After(now) {
			at = now.Add(-time.Hour)
		}
		cwd := filepath.Join("/work", projects[rnd(int64(len(projects)))])
		if d == 0 && len(jobs) > 0 && jobs[0].Worktree != "" {
			cwd = jobs[0].Worktree
		}
		in := 200000 + rnd(2000000)
		cached := in * 8 / 10
		body := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":"codex-demo-%d","cwd":%q}}`+"\n"+
			`{"timestamp":%q,"type":"turn_context","payload":{"cwd":%q,"model":"gpt-demo-codex"}}`+"\n"+
			`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":%d}}}}`+"\n",
			at.UTC().Format(time.RFC3339), d, cwd, at.UTC().Format(time.RFC3339), cwd, at.Add(time.Minute).UTC().Format(time.RFC3339), in, cached, 2000+rnd(30000))
		write(filepath.Join(logs, "codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02"), fmt.Sprintf("rollout-demo-%d.jsonl", d)), body)
	}
}
