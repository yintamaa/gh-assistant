package profiles

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultsAreSafe(t *testing.T) {
	p := Defaults("demo", "example/demo")
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.Claim.Mode != ClaimNone || p.ForcePush || p.Update != "merge" {
		t.Fatalf("defaults must not comment or force-push: %+v", p)
	}
}

func TestExampleProfilesValidate(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "examples", "profiles", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no example profiles: %v", err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		id := strings.TrimSuffix(filepath.Base(f), ".json")
		p, err := Parse(id, data)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if err := p.Validate(); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
}

func TestParse(t *testing.T) {
	tests := []struct {
		name    string
		json    string
		check   func(t *testing.T, p Profile)
		wantErr string
	}{
		{
			name: "fills defaults",
			json: `{"upstream":"example/demo"}`,
			check: func(t *testing.T, p Profile) {
				if p.ID != "demo" || p.ForkRemote != "fork" || p.Claim.Mode != ClaimNone || p.Claim.Template != DefaultClaimTemplate || p.DefaultBranch != "main" {
					t.Fatalf("%+v", p)
				}
			},
		},
		{
			name: "nested object merges field by field",
			json: `{"upstream":"example/demo","claim":{"mode":"comment","renewHours":12}}`,
			check: func(t *testing.T, p Profile) {
				if p.Claim.Mode != ClaimComment || p.Claim.RenewHours != 12 || p.Claim.Template != DefaultClaimTemplate {
					t.Fatalf("%+v", p.Claim)
				}
			},
		},
		{
			name: "arrays replace",
			json: `{"upstream":"example/demo","verify":["make test"]}`,
			check: func(t *testing.T, p Profile) {
				if len(p.Verify) != 1 || p.Verify[0] != "make test" {
					t.Fatalf("%v", p.Verify)
				}
			},
		},
		{
			name: "scan filters default and merge",
			json: `{"upstream":"example/demo","scan":{"paths":["src/"],"skipScopes":["web"],"batchSize":0}}`,
			check: func(t *testing.T, p Profile) {
				s := p.Scan
				if len(s.Paths) != 1 || len(s.SkipScopes) != 1 || s.MaxAgeHours != DefaultMaxAgeHours || s.BatchSize != 0 || s.BatchMinutes != DefaultBatchMinutes {
					t.Fatalf("%+v", s)
				}
			},
		},
		{name: "upstream required", json: `{"defaultBranch":"main"}`, wantErr: "upstream is required"},
		{name: "unknown field rejected", json: `{"upstream":"example/demo","verfy":["x"]}`, wantErr: "unknown field"},
		{name: "mismatched id rejected", json: `{"upstream":"example/demo","id":"other"}`, wantErr: "does not match"},
		{name: "not json", json: `{`, wantErr: "profile demo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := Parse("demo", []byte(tt.json))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tt.check(t, p)
		})
	}
}

func TestValidate(t *testing.T) {
	base := Defaults("demo", "example/demo")
	base.Claim = Claim{Mode: ClaimComment, Template: DefaultClaimTemplate, RenewHours: 20, StaleTakeoverHours: 24}
	base.PRTemplate = ".github/pull_request_template.md"
	tests := []struct {
		name    string
		mutate  func(*Profile)
		wantErr string
	}{
		{name: "ok", mutate: func(*Profile) {}},
		{name: "bad upstream", mutate: func(p *Profile) { p.Upstream = "demo" }, wantErr: "owner/name"},
		{name: "bad claim mode", mutate: func(p *Profile) { p.Claim.Mode = "always" }, wantErr: "claim.mode"},
		{name: "empty template", mutate: func(p *Profile) { p.Claim.Template = "" }, wantErr: "claim.template"},
		{name: "renew after stale", mutate: func(p *Profile) { p.Claim.RenewHours = 30 }, wantErr: "renewHours"},
		{name: "rebase without force push", mutate: func(p *Profile) { p.Update = "rebase" }, wantErr: "forcePush"},
		{name: "fork remote origin", mutate: func(p *Profile) { p.ForkRemote = "origin" }, wantErr: "forkRemote"},
		{name: "template outside repo", mutate: func(p *Profile) { p.PRTemplate = "../x.md" }, wantErr: "prTemplate"},
		{name: "language", mutate: func(p *Profile) { p.Language = "fr" }, wantErr: "language"},
		{name: "negative max age", mutate: func(p *Profile) { p.Scan.MaxAgeHours = -1 }, wantErr: "must not be negative"},
		{name: "batch of one", mutate: func(p *Profile) { p.Scan.BatchSize = 1 }, wantErr: "at least 2"},
		{name: "batch without window", mutate: func(p *Profile) { p.Scan.BatchMinutes = 0 }, wantErr: "batchMinutes"},
		{name: "batch off without window", mutate: func(p *Profile) { p.Scan.BatchSize, p.Scan.BatchMinutes = 0, 0 }},
		{name: "scope with separator", mutate: func(p *Profile) { p.Scan.SkipScopes = []string{"web/ui"} }, wantErr: "skipScopes"},
		{name: "empty scope", mutate: func(p *Profile) { p.Scan.SkipScopes = []string{" "} }, wantErr: "skipScopes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := base
			tt.mutate(&p)
			err := p.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err=%v want %q", err, tt.wantErr)
			}
		})
	}
}

func TestRenderClaimAndPaths(t *testing.T) {
	p := Defaults("demo", "example/demo")
	p.Claim = Claim{Mode: ClaimComment, Template: "Claim: {{.Summary}}\nPlan: {{.Plan}}\nETA: {{.ETA}}\nAgent: yes ({{.Machine}} / {{.Branch}})"}
	text, err := p.RenderClaim(ClaimVars{Summary: "fix reconnect", Plan: "add test, fix", ETA: "2 days", Machine: "mac", Branch: "fix/1"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Claim: fix reconnect\nPlan: add test, fix\nETA: 2 days\nAgent: yes (mac / fix/1)"; text != want {
		t.Fatalf("got %q", text)
	}
	if got := p.CheckoutDir("/work"); got != filepath.Join("/work", "example", "demo") {
		t.Fatalf("checkout %q", got)
	}
	if got := p.WorktreeDir("/work", 42); got != filepath.Join("/work", "example", "demo")+"-42" {
		t.Fatalf("worktree %q", got)
	}
	p.Checkout = "/elsewhere/demo"
	if got := p.WorktreeDir("/work", 42); got != "/elsewhere/demo-42" {
		t.Fatalf("worktree override %q", got)
	}
	if got := p.ForkURL("your-github-login"); got != "git@github.com:your-github-login/demo.git" {
		t.Fatalf("fork %q", got)
	}
	p.Claim.Template = "Claim: {{.Nope}}"
	if _, err := p.RenderClaim(ClaimVars{}); err == nil {
		t.Fatal("unknown template field accepted")
	}
	if IDFor("Example/My.Repo") != "my-repo" {
		t.Fatalf("IDFor=%q", IDFor("Example/My.Repo"))
	}
}
