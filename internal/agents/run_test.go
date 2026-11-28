package agents

import (
	"strings"
	"testing"
)

func TestCodexAndClaudeArgs(t *testing.T) {
	e := Execution{Provider: "codex", Model: "m1", Command: "/x/codex", Effort: "high"}
	got := strings.Join(codexArgs(e, Task{Dir: "/wt", Write: true}, "/s.json", "/o.json"), " ")
	for _, want := range []string{"exec --model m1 --sandbox workspace-write --cd /wt", "--output-schema /s.json --output-last-message /o.json", `model_reasoning_effort="high"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("codex args %q missing %q", got, want)
		}
	}
	if !strings.HasSuffix(got, " -") {
		t.Fatal("prompt must come from stdin")
	}
	if ro := strings.Join(codexArgs(e, Task{Dir: "/wt"}, "s", "o"), " "); !strings.Contains(ro, "--sandbox read-only") {
		t.Fatalf("read-only role got %q", ro)
	}
	c := Execution{Provider: "claude", Model: "opus", Command: "/x/claude", Effort: "max"}
	got = strings.Join(claudeRunArgs(c, Task{Schema: []byte(`{}`)}), " ")
	if !strings.Contains(got, "--allowedTools Read,Glob,Grep --no-session-persistence") || strings.Contains(got, "Bash") || !strings.Contains(got, "--permission-mode dontAsk") {
		t.Fatalf("claude read-only args %q", got)
	}
	if got := strings.Join(claudeRunArgs(c, Task{Write: true}), " "); !strings.Contains(got, "Edit,Write,Bash") {
		t.Fatalf("claude implement args %q", got)
	}
}

func TestParseCodexReview(t *testing.T) {
	out := `Reviewed 3 files.

- [P1] Off-by-one when the list is empty — internal/scan/scan.go:120-124
  The loop reads index 0 before checking length.
- [P3] Typo in comment
  docs/design.md:4 spelling.
Some trailing text.`
	f := ParseCodexReview(out)
	if len(f) != 2 || f[0].Severity != "P1" || f[0].File != "internal/scan/scan.go" || f[0].Line != 120 || !strings.Contains(f[0].Detail, "index 0") {
		t.Fatalf("%+v", f)
	}
	if f[1].Severity != "P3" || f[1].File != "docs/design.md" || f[1].Line != 4 {
		t.Fatalf("%+v", f[1])
	}
	if got := ParseCodexReview("No issues found."); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}
