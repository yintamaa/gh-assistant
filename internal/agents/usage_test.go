package agents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexExecUsage(t *testing.T) {
	out := `{"type":"thread.started","thread_id":"t"}
not json
{"type":"turn.completed","usage":{"input_tokens":900,"cached_input_tokens":300,"output_tokens":40,"reasoning_output_tokens":10}}
{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":10}}
{"type":"item.completed","item":{"text":"tokens are words"}}`
	u, ok := CodexExecUsage([]byte(out))
	if !ok || u != (Usage{Input: 700, CacheRead: 300, Output: 50, Reasoning: 10}) || u.Total() != 1050 {
		t.Fatalf("usage %+v ok=%v", u, ok)
	}
	// A cumulative token_count wins over the turn sums.
	out += "\n" + `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2000,"cached_input_tokens":500,"cache_write_input_tokens":100,"output_tokens":60}}}}`
	if u, _ := CodexExecUsage([]byte(out)); u != (Usage{Input: 1400, CacheWrite: 100, CacheRead: 500, Output: 60}) {
		t.Fatalf("cumulative %+v", u)
	}
	if _, ok := CodexExecUsage([]byte("plain text output\n")); ok {
		t.Fatal("usage from output without any")
	}
}

func TestClaudeResultUsage(t *testing.T) {
	var res struct {
		Usage      *ClaudeCounts               `json:"usage"`
		ModelUsage map[string]claudeModelUsage `json:"modelUsage"`
	}
	data := `{"type":"result","subtype":"error_max_turns","usage":{"input_tokens":5,"cache_creation_input_tokens":10,"cache_read_input_tokens":100,"output_tokens":20,"server_tool_use":{}},
	  "modelUsage":{"m-main":{"inputTokens":5,"outputTokens":20,"cacheReadInputTokens":100,"cacheCreationInputTokens":10},"m-small":{"inputTokens":1,"outputTokens":2}}}`
	if err := json.Unmarshal([]byte(data), &res); err != nil {
		t.Fatal(err)
	}
	if u, ok := claudeResultUsage(res.Usage, res.ModelUsage); !ok || u != (Usage{Input: 6, CacheWrite: 10, CacheRead: 100, Output: 22}) {
		t.Fatalf("model usage %+v", u)
	}
	if u, _ := claudeResultUsage(res.Usage, nil); u.Total() != 135 {
		t.Fatalf("usage %+v", u)
	}
}

func TestReviewUsageReadsTheReviewSession(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	since := time.Now().Add(-time.Minute)
	day := filepath.Join(home, "sessions", time.Now().Format("2006/01/02"))
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	session := func(id, cwd string, in int) string {
		return `{"timestamp":"` + ts + `","type":"session_meta","payload":{"id":"` + id + `","timestamp":"` + ts + `","cwd":"` + cwd + `"}}` + "\n" +
			`{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10,"output_tokens":1}}}}` + "\n" +
			`{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":` + strings.Repeat("9", in) + `,"output_tokens":5}}}}` + "\n"
	}
	os.WriteFile(filepath.Join(day, "rollout-1.jsonl"), []byte(session("r1", dir, 3)), 0o600)
	os.WriteFile(filepath.Join(day, "rollout-2.jsonl"), []byte(session("other", t.TempDir(), 4)), 0o600)
	// Someone's own session in the same worktree is not the review's.
	own := strings.Replace(session("mine", dir, 4), `"cwd"`, `"source":"vscode","cwd"`, 1)
	os.WriteFile(filepath.Join(day, "rollout-3.jsonl"), []byte(own), 0o600)
	// A session that reported no counts has unknown usage.
	os.WriteFile(filepath.Join(day, "rollout-4.jsonl"), []byte(strings.SplitAfter(session("empty", dir, 1), "\n")[0]), 0o600)
	u, sessions, ok := ReviewUsage(home, dir, since)
	if !ok || u != (Usage{Input: 999, Output: 5}) || sessions != SessionHash("r1") {
		t.Fatalf("usage %+v sessions %q ok %v", u, sessions, ok)
	}
	if _, _, ok := ReviewUsage(home, dir, time.Now().Add(time.Hour)); ok {
		t.Fatal("found a session older than the review")
	}
}

func TestArgsCarryUsageAndTurnLimits(t *testing.T) {
	e := Execution{Provider: "codex", Model: "m1", Command: "/x/codex"}
	if got := strings.Join(codexArgs(e, Task{Dir: "/wt"}, "s", "o"), " "); !strings.Contains(got, " --json ") {
		t.Fatalf("codex args %q", got)
	}
	c := Execution{Provider: "claude", Model: "opus", Command: "/x/claude"}
	if got := strings.Join(claudeRunArgs(c, Task{MaxTurns: 40}), " "); !strings.Contains(got, "--max-turns 40") {
		t.Fatalf("claude args %q", got)
	}
	if got := strings.Join(claudeRunArgs(c, Task{}), " "); strings.Contains(got, "--max-turns") {
		t.Fatalf("claude args %q", got)
	}
}
