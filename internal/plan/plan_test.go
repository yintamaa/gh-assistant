package plan

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/state"
)

type fakeResolver struct{ unavailable map[string]bool }

func (f fakeResolver) ResolvePool(_ context.Context, refs []agents.AgentRef) []agents.PoolEntry {
	var out []agents.PoolEntry
	for _, r := range refs {
		e := agents.PoolEntry{Ref: r}
		if f.unavailable[r.Provider] {
			e.Error = r.Provider + " not installed"
		} else {
			e.Execution = &agents.Execution{Provider: r.Provider, Model: r.Model, Command: "/bin/" + r.Provider, Effort: r.Effort}
		}
		out = append(out, e)
	}
	return out
}

type fakeIssues struct {
	issue ghx.Issue
	state string
	err   error
}

func (f fakeIssues) GetIssue(context.Context, string, int) (ghx.Issue, string, error) {
	return f.issue, f.state, f.err
}

type fakeRemotes map[string]string

func (f fakeRemotes) RemoteURL(_ context.Context, _ string, remote string) (string, error) {
	if u, ok := f[remote]; ok {
		return u, nil
	}
	return "", errors.New("no such remote")
}

func TestSameRemote(t *testing.T) {
	if !sameRemote("https://github.com/someone/persona.git", "git@github.com:someone/persona.git") || sameRemote("git@github.com:other/persona.git", "git@github.com:someone/persona.git") {
		t.Fatal("sameRemote")
	}
}

func loadConfig(t *testing.T, checkout string) *config.Loaded {
	t.Helper()
	l, err := config.Parse([]byte(`{
	  "agents": {"triage":"codex:fast@low","implement":"claude:opus,codex:big@high","review":"codex:big@high","reply":"claude:sonnet"},
	  "workdir": "/work",
	  "limits": {"activeClaimsPerRepo":1,"reviewRounds":6},
	  "profiles": {
	    "persona": {"upstream": "example/persona", "checkout": "` + checkout + `",
	      "claim": {"mode": "comment", "template": "Claim: {{.Summary}}\nPlan: {{.Plan}}\nETA: {{.ETA}}\nAgent: yes ({{.Machine}} / {{.Branch}})", "renewHours": 20, "staleTakeoverHours": 24},
	      "prTemplate": ".github/pull_request_template.md", "verify": ["go build ./...", "go test ./..."]},
	    "botmux": {"upstream": "example/botmux", "claim": {"mode": "optional"}}
	  }
	}`))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestParseTarget(t *testing.T) {
	cfg := loadConfig(t, "/x/persona")
	tests := []struct {
		in   string
		repo string
		ok   bool
	}{
		{"persona#12", "persona", true},
		{"example/persona#12", "persona", true},
		{"botmux#3", "botmux", true},
		{"persona", "", false},
		{"persona#0", "", false},
		{"persona#abc", "", false},
		{"other#1", "", false},
	}
	for _, tt := range tests {
		got, err := ParseTarget(tt.in, cfg.Profiles)
		if (err == nil) != tt.ok || got.Repo != tt.repo {
			t.Fatalf("%q: got %+v err %v", tt.in, got, err)
		}
	}
}

func TestBuildDryRunPlan(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "persona")
	if err := os.MkdirAll(filepath.Join(checkout, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".github", "pull_request_template.md"), []byte("## Summary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig(t, checkout)
	store := state.Store{Dir: filepath.Join(root, "home")}
	busy := state.Job{ID: "persona-7", Repo: "persona", Issue: 7, Stage: "implement"}
	if err := store.Save(&busy, time.Now()); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, root)

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	p, err := Build(context.Background(), Inputs{
		Config:   cfg,
		Resolver: fakeResolver{unavailable: map[string]bool{"claude": true}},
		Issues: fakeIssues{state: "OPEN", issue: ghx.Issue{Number: 42, Title: "Hub: reconnect drops node!", Comments: []ghx.Comment{
			{Author: "other", Body: "Claim: mine", CreatedAt: now.Add(-time.Hour)},
		}}},
		Remotes: fakeRemotes{"fork": "git@github.com:other/persona.git"},
		Login:   "someone",
		Store:   store,
		Now:     now,
		Machine: "mac-1",
	}, Target{Repo: "persona", Issue: 42})
	if err != nil {
		t.Fatal(err)
	}
	j := p.Job
	if j.Worktree != filepath.Join(root, "persona-42") || j.Branch != "assistant/42-hub-reconnect-drops-node" {
		t.Fatalf("worktree=%s branch=%s", j.Worktree, j.Branch)
	}
	// claude is unavailable: implement pins the codex fallback, reply has nothing.
	if j.Executions["implement"].String() != "codex:big@high" || j.Executions["triage"].String() != "codex:fast@low" {
		t.Fatalf("executions=%+v", j.Executions)
	}
	if _, ok := j.Executions["reply"]; ok {
		t.Fatal("reply pinned to an unavailable agent")
	}
	wantClaim := "Claim: Hub: reconnect drops node!\nPlan: <written by the triage agent>\nETA: <estimated by the triage agent>\nAgent: yes (mac-1 / assistant/42-hub-reconnect-drops-node)"
	if j.ClaimText != wantClaim {
		t.Fatalf("claim=%q", j.ClaimText)
	}
	if !p.PRTemplateOK || len(j.Verify) != 2 || p.ForkURL != "git@github.com:someone/persona.git" {
		t.Fatalf("plan=%+v", p)
	}
	warnings := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"role reply has no available agent", "same agent as implement", "claimed by @other", "limit reached (1/1)", `remote "fork" is git@github.com:other/persona.git`} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings missing %q:\n%s", want, warnings)
		}
	}
	if after := snapshot(t, root); after != before {
		t.Fatalf("dry-run plan changed files:\nbefore %s\nafter  %s", before, after)
	}
	if err := Execute(context.Background(), p); !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("Execute err=%v", err)
	}
}

func TestBuildWithoutIssueReader(t *testing.T) {
	cfg := loadConfig(t, "/nonexistent/persona")
	p, err := Build(context.Background(), Inputs{Config: cfg, Resolver: fakeResolver{}, Store: state.Store{Dir: t.TempDir()}}, Target{Repo: "botmux", Issue: 5})
	if err == nil && (p.Job.Worktree != "/work/example/botmux-5" || p.ForkURL != "") {
		t.Fatalf("worktree=%s fork=%q", p.Job.Worktree, p.ForkURL)
	}
	if err != nil {
		t.Fatal(err)
	}
	if p.Job.Branch != "assistant/5" || !strings.HasPrefix(p.Job.ClaimText, "Claim: <issue title>") || p.Job.PRTemplate != "" {
		t.Fatalf("%+v", p.Job)
	}
}

func TestPhase1WriterRefusesEverything(t *testing.T) {
	w := writer()
	ctx := context.Background()
	if err := w.Comment(ctx, "o/r", 1, "Claim: x"); !errors.Is(err, ghx.ErrWriteRefused) {
		t.Fatalf("comment err=%v", err)
	}
	if err := w.Push(ctx, "/tmp", "fork", "b"); !errors.Is(err, ghx.ErrWriteRefused) {
		t.Fatalf("push err=%v", err)
	}
	if _, err := w.OpenPR(ctx, "o/r", "fork:b", "main", "t", "b"); !errors.Is(err, ghx.ErrWriteRefused) {
		t.Fatalf("pr err=%v", err)
	}
}

// snapshot lists every path and size under root.
func snapshot(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		b.WriteString(path + ":" + info.ModTime().String() + ";")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}
