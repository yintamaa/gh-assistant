package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUsageCommand(t *testing.T) {
	home := t.TempDir()
	logs := t.TempDir()
	t.Setenv("GH_ASSISTANT_HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(logs, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(logs, "codex"))
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.Local)
	usageNow = func() time.Time { return now }
	t.Cleanup(func() { usageNow = time.Now })
	rollout := filepath.Join(logs, "codex", "sessions", "2026", "03", "10", "rollout-x.jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	ts := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	body := `{"timestamp":"` + ts + `","type":"session_meta","payload":{"id":"x","cwd":"` + filepath.Join(logs, "proj") + `"}}` + "\n" +
		`{"timestamp":"` + ts + `","type":"turn_context","payload":{"model":"gpt-test"}}` + "\n" +
		`{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1500000,"cached_input_tokens":1000000,"output_tokens":2500}}}}` + "\n"
	if err := os.WriteFile(rollout, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCLI(t, "usage", "--days", "7", "--by", "model")
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"All agents on this machine: today 1.5M", "gh-assistant's own calls: today 0 of 10M per day", "gpt-test (Codex)", "500K", "1M", "2.5K", "no Claude Code logs at"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	code, out, _ = runCLI(t, "usage", "--json", "--days", "30")
	var rep struct {
		Days     int `json:"days"`
		Projects []struct {
			Name  string `json:"name"`
			Total int64  `json:"total"`
		} `json:"projects"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil || rep.Days != 30 || len(rep.Projects) != 1 || rep.Projects[0].Name != "proj" || rep.Projects[0].Total != 1502500 {
		t.Fatalf("json: code=%d %+v\n%s", code, rep, out)
	}
	if _, err := os.Stat(filepath.Join(home, "usage", "index.json")); err != nil {
		t.Fatal("no index written")
	}
	// gh-assistant only: the codex session is not its own, so nothing.
	code, out, errOut = runCLI(t, "usage", "--scope", "own", "--by", "model")
	if code != 0 || !strings.Contains(out, "gh-assistant only: today 0") || !strings.Contains(out, "no gh-assistant agent calls recorded in the last 7 days") || strings.Contains(out, "gpt-test") {
		t.Fatalf("scope own: code=%d err=%q\n%s", code, errOut, out)
	}
	code, out, _ = runCLI(t, "usage", "--scope", "own", "--json")
	if code != 0 || !strings.Contains(out, `"scope": "own"`) {
		t.Fatalf("scope own json: code=%d\n%s", code, out)
	}
	for _, bad := range [][]string{{"usage", "--days", "0"}, {"usage", "--by", "week"}, {"usage", "extra"}, {"usage", "--scope", "mine"}} {
		if code, _, _ := runCLI(t, bad...); code != 2 {
			t.Fatalf("%v: code %d", bad, code)
		}
	}
}
