package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yintamaa/gh-assistant/internal/profiles"

	"github.com/yintamaa/gh-assistant/internal/risk"
)

const demoProfile = `{"upstream":"example/demo","defaultBranch":"main"}`

func TestParse(t *testing.T) {
	tests := []struct {
		name        string
		json        string
		wantErr     string
		wantWarn    string
		wantNoWarn  string
		checkRepos  string
		checkPoolOf string
		checkPool   string
	}{
		{
			name: "full example",
			json: `{
			  "agents": {"triage":"codex:fast@low","implement":"claude:opus,codex:big@high","review":"codex:big@high","reply":"claude:sonnet"},
			  "identity": {"github":"your-github-login"},
			  "workdir": "~/code",
			  "limits": {"activeClaimsPerRepo":2,"reviewRounds":6},
			  "repos": ["demo"],
			  "profiles": {"demo": ` + demoProfile + `}}`,
			checkRepos:  "demo",
			checkPoolOf: "implement",
			checkPool:   "claude:opus,codex:big@high",
			wantNoWarn:  "identical",
		},
		{name: "empty uses defaults", json: ``, checkRepos: "", wantWarn: "agents.implement is empty"},
		{name: "repos default to all profiles", json: `{"profiles":{"b":{"upstream":"example/b"},"a":{"upstream":"example/a"}}}`, checkRepos: "a,b"},
		{name: "unknown role", json: `{"agents":{"coder":"codex:m"}}`, wantErr: "unknown role"},
		{name: "pool injection rejected", json: `{"agents":{"implement":"codex:--yolo"}}`, wantErr: "agents.implement"},
		{name: "unknown top-level field", json: `{"agent":{}}`, wantErr: "unknown field"},
		{name: "unbound repo", json: `{"repos":["nope"]}`, wantErr: `"nope" has no profile`},
		{name: "duplicate repo", json: `{"repos":["demo","demo"],"profiles":{"demo":` + demoProfile + `}}`, wantErr: "listed twice"},
		{name: "negative limit", json: `{"limits":{"reviewRounds":-1}}`, wantErr: "negative"},
		{name: "invalid profile", json: `{"profiles":{"demo":{"upstream":"example/demo","claim":{"mode":"sometimes"}}}}`, wantErr: "claim.mode"},
		{name: "profile without upstream", json: `{"profiles":{"demo":{"defaultBranch":"main"}}}`, wantErr: "upstream is required"},
		{name: "identical review pool warns", json: `{"agents":{"implement":"codex:m@high","review":" codex:m@high "}}`, wantWarn: "identical"},
		{name: "identical review pool allowed", json: `{"allowSameReviewPool":true,"agents":{"implement":"codex:m@high","review":"codex:m@high"}}`, wantNoWarn: "identical"},
		{name: "same first choice warns", json: `{"agents":{"implement":"codex:m,claude:o","review":"codex:m"}}`, wantWarn: "separate session"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, err := Parse([]byte(tt.json))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err=%v want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			warnings := strings.Join(l.Warnings, "\n")
			if tt.wantWarn != "" && !strings.Contains(warnings, tt.wantWarn) {
				t.Fatalf("warnings %q missing %q", warnings, tt.wantWarn)
			}
			if tt.wantNoWarn != "" && strings.Contains(warnings, tt.wantNoWarn) {
				t.Fatalf("unexpected warning %q", warnings)
			}
			if strings.Join(l.Config.Repos, ",") != tt.checkRepos {
				t.Fatalf("repos=%v", l.Config.Repos)
			}
			if tt.checkPoolOf != "" {
				var got []string
				for _, r := range l.Pools[tt.checkPoolOf] {
					got = append(got, r.String())
				}
				if strings.Join(got, ",") != tt.checkPool {
					t.Fatalf("pool=%v", got)
				}
			}
		})
	}
}

func TestLoadMissingAndHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GH_ASSISTANT_HOME", dir)
	if DefaultPath() != filepath.Join(dir, "config.json") {
		t.Fatalf("DefaultPath=%s", DefaultPath())
	}
	l, err := Load(DefaultPath())
	if err != nil {
		t.Fatal(err)
	}
	if l.Exists || !strings.Contains(l.Warnings[0], "no config") || l.Config.Limits.ReviewRounds != 6 || l.Workdir() != DefaultWorkdir {
		t.Fatalf("%+v", l)
	}
	if err := os.WriteFile(DefaultPath(), []byte(`{"limits":{"reviewRounds":3}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err = Load(DefaultPath())
	if err != nil || !l.Exists || l.Config.Limits.ReviewRounds != 3 || l.Config.Limits.ActiveClaimsPerRepo != 2 {
		t.Fatalf("l=%+v err=%v", l, err)
	}
}

func TestAddProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	p := profiles.Defaults("demo", "example/demo")
	p.Verify = []string{"make test"}
	// Missing file: created, repos stays empty (= all profiles).
	if err := AddProfile(path, p); err != nil {
		t.Fatal(err)
	}
	l, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Profiles["demo"]; got.Upstream != "example/demo" || got.Verify[0] != "make test" || strings.Join(l.Config.Repos, ",") != "demo" {
		t.Fatalf("%+v repos=%v", got, l.Config.Repos)
	}
	// Existing settings are kept and an explicit repos list gains the ID.
	if err := os.WriteFile(path, []byte(`{"agents":{"review":"codex:m"},"workdir":"~/code","repos":["demo"],"profiles":{"demo":`+demoProfile+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AddProfile(path, profiles.Defaults("other", "example/other")); err != nil {
		t.Fatal(err)
	}
	l, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if l.Config.Agents["review"] != "codex:m" || l.Config.Workdir != "~/code" || strings.Join(l.Config.Repos, ",") != "demo,other" {
		t.Fatalf("%+v", l.Config)
	}
	bad := profiles.Defaults("bad", "example/bad")
	bad.Update = "rebase"
	if err := AddProfile(path, bad); err == nil {
		t.Fatal("invalid profile written")
	}
}

func TestGates(t *testing.T) {
	l, err := Parse([]byte(`{"gates":{"claim":"auto"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if l.GateFor("claim") != GateAuto || l.GateFor("submit") != GateConfirm || l.GateFor("triage") != GateAuto {
		t.Fatalf("gates claim=%s submit=%s", l.GateFor("claim"), l.GateFor("submit"))
	}
	for _, bad := range []string{`{"gates":{"deploy":"auto"}}`, `{"gates":{"claim":"maybe"}}`, `{"gates":{"review":"off"}}`, `{"watch":{"scanSeconds":-1}}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if l.Config.Watch.GraceSeconds != 60 || l.Config.Watch.BabysitSeconds != 3600 {
		t.Fatalf("watch defaults %+v", l.Config.Watch)
	}
}

func TestParseErrorsAreStable(t *testing.T) {
	data := []byte(`{"agents": {"zeta": "x", "alpha": "y"}, "gates": {"submit": "maybe", "claim": "never", "babysit": "sometimes"}}`)
	_, first := Parse(data)
	if first == nil {
		t.Fatal("invalid config accepted")
	}
	for i := 0; i < 20; i++ {
		if _, err := Parse(data); err == nil || err.Error() != first.Error() {
			t.Fatalf("error text changed between parses:\n%v\n%v", first, err)
		}
	}
	if !strings.Contains(first.Error(), "agents.alpha") || strings.Index(first.Error(), "gates.babysit") > strings.Index(first.Error(), "gates.submit") {
		t.Fatalf("errors not in key order: %v", first)
	}
}

func TestBudgetDefaultsAndValidation(t *testing.T) {
	l, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if b := l.Config.Budget; b.PerJobTokens != 2_000_000 || b.PerDayTokens != 10_000_000 || b.PerRepoDayTokens != 5_000_000 || b.ClaudeMaxTurns != 60 {
		t.Fatalf("defaults %+v", b)
	}
	l, err = Parse([]byte(`{"budget": {"perDayTokens": 0}}`))
	if err != nil || l.Config.Budget.PerDayTokens != 0 || l.Config.Budget.PerJobTokens != 2_000_000 {
		t.Fatalf("partial budget %+v %v", l, err)
	}
	if _, err := Parse([]byte(`{"budget": {"perJobTokens": -1}}`)); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("negative budget: %v", err)
	}
}

func TestRiskConfirm(t *testing.T) {
	l, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[risk.Level][2]bool{risk.High: {true, true}, risk.Low: {false, true}, risk.None: {false, false}, "": {true, true}}
	for level, w := range want {
		if got := [2]bool{l.RiskConfirm(level, CheckpointStart), l.RiskConfirm(level, CheckpointSubmit)}; got != w {
			t.Errorf("default %q: start/submit = %v, want %v", level, got, w)
		}
	}
	l, err = Parse([]byte(`{"risk":{"confirm":{"P1":[],"P2":["submit"]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if l.RiskConfirm(risk.Low, CheckpointSubmit) || !l.RiskConfirm(risk.None, CheckpointSubmit) || !l.RiskConfirm(risk.High, CheckpointStart) {
		t.Error("an explicit list replaces that level's default; other levels keep theirs")
	}
	for _, bad := range []string{`{"risk":{"confirm":{"P3":[]}}}`, `{"risk":{"confirm":{"P0":["claim"]}}}`} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "risk.confirm") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
