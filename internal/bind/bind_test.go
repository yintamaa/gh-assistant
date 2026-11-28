package bind

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/profiles"
)

const claimGuide = "## How a change gets in\n\n" +
	"3. **Claim it** with a comment starting `Claim:`, then `Plan:` and `ETA:`. If an Agent does the work, add " +
	"`Agent: yes (<machine id> / <branch>)`. Someone else's claim updated in the last 24 hours means leave it alone; " +
	"after 24 hours without an update you may post `Take over:` with the reason.\n" +
	"4. Bring it up to date by merging `origin/main` (preferred over a rebase), and never force-push.\n\n" +
	"## Verifying\n\n```sh\nscripts/ci/server.sh    # Go hub\n$ python3 scripts/privacy_check.py\nnpm install\n```\n" +
	"Also run `cd server && GOTOOLCHAIN=auto go build ./...` and `go test ./<pkg>/...`.\n"

func TestInferClaim(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		mode     string
		template string
		stale    int
		renew    int
	}{
		{name: "full protocol", text: claimGuide, mode: profiles.ClaimComment,
			template: "Claim: {{.Summary}}\nPlan: {{.Plan}}\nETA: {{.ETA}}\nAgent: yes ({{.Machine}} / {{.Branch}})", stale: 24, renew: 20},
		{name: "claim only", text: "Please claim the issue with a comment starting with `Claim:` first.", mode: profiles.ClaimComment, template: "Claim: {{.Summary}}"},
		{name: "optional", text: "Leave a comment on the issue saying you are working on it.", mode: profiles.ClaimOptional, template: profiles.DefaultClaimTemplate},
		{name: "nothing", text: "Thanks for contributing! Open a PR.", mode: profiles.ClaimNone, template: profiles.DefaultClaimTemplate},
		{name: "word claim without protocol", text: "We make no claim about stability.", mode: profiles.ClaimNone, template: profiles.DefaultClaimTemplate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, ev := InferClaim(tt.text)
			if c.Mode != tt.mode || c.Template != tt.template || c.StaleTakeoverHours != tt.stale || c.RenewHours != tt.renew {
				t.Fatalf("got %+v (%v)", c, ev)
			}
			if len(ev) == 0 {
				t.Fatal("no evidence")
			}
		})
	}
}

func TestInferUpdate(t *testing.T) {
	tests := []struct {
		text   string
		update string
		force  bool
	}{
		{claimGuide, "merge", false},
		{"Please rebase onto main before review; force-pushing is fine.", "rebase", true},
		{"Please rebase onto main. Never force-push.", "merge", false},
		{"Nothing about branches here.", "merge", false},
	}
	for _, tt := range tests {
		u, f, ev := InferUpdate(tt.text)
		if u != tt.update || f != tt.force {
			t.Fatalf("%q: got %s/%v (%v)", tt.text, u, f, ev)
		}
		p := profiles.Defaults("x", "example/x")
		p.Update, p.ForcePush = u, f
		if err := p.Validate(); err != nil {
			t.Fatalf("%q: inferred an invalid combination: %v", tt.text, err)
		}
	}
}

func TestInferCommitAndLanguage(t *testing.T) {
	zh := "\u4fee\u590d\u4f1a\u8bdd\u6062\u590d\u4e22\u5931" // Chinese description
	tests := []struct {
		name     string
		text     string
		subjects []string
		commit   string
		lang     string
	}{
		{name: "conventional english", subjects: []string{"fix(worker): drop stale turn", "feat: add flag", "docs: typo", "Merge pull request #1"}, commit: "conventional", lang: "en"},
		{name: "conventional chinese", subjects: []string{"fix(worker): " + zh, "feat(card): " + zh, "test: " + zh}, commit: "type(scope): description written in Chinese", lang: "zh"},
		{name: "free-form history", subjects: []string{"Fix the thing", "Add docs", "Bump deps", "chore: x"}, commit: "free-form", lang: "en"},
		{name: "doc mention, no history", text: "We use Conventional Commits.", commit: "conventional", lang: "en"},
		{name: "chinese docs, no history", text: zh + zh + " README", commit: "conventional", lang: "zh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			commit, _ := InferCommit(tt.text, tt.subjects)
			lang, _ := InferLanguage(tt.subjects, tt.text)
			if commit != tt.commit || lang != tt.lang {
				t.Fatalf("commit=%q lang=%q", commit, lang)
			}
		})
	}
}

func TestInferVerify(t *testing.T) {
	cmds, _ := InferVerify(claimGuide, nil)
	want := "scripts/ci/server.sh|python3 scripts/privacy_check.py|cd server && GOTOOLCHAIN=auto go build ./..."
	if strings.Join(cmds, "|") != want {
		t.Fatalf("from guide: %q", cmds)
	}
	tests := []struct {
		name      string
		manifests map[string]string
		want      string
	}{
		{name: "makefile", manifests: map[string]string{"Makefile": "build:\n\tgo build\ntest: build\n\tgo test\nlint:\n"}, want: "make test|make lint"},
		{name: "bun scripts", manifests: map[string]string{"package.json": `{"scripts":{"build":"tsc","test":"vitest","dev":"x"}}`, "bun.lock": ""}, want: "bun run build|bun run test"},
		{name: "npm default", manifests: map[string]string{"package.json": `{"scripts":{"lint":"eslint"}}`}, want: "npm run lint"},
		{name: "go module", manifests: map[string]string{"go.mod": ""}, want: "go build ./...|go test ./..."},
		{name: "nothing", manifests: map[string]string{}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ev := InferVerify("no commands here", tt.manifests)
			if strings.Join(got, "|") != tt.want || len(ev) == 0 {
				t.Fatalf("got %q ev %v", got, ev)
			}
		})
	}
}

type fakeReader struct {
	repos   map[string]ghx.Repo
	dirs    map[string][]ghx.Entry
	files   map[string]string
	commits []string
	calls   []string
}

func (f *fakeReader) GetRepo(_ context.Context, name string) (ghx.Repo, error) {
	f.calls = append(f.calls, "repo "+name)
	if r, ok := f.repos[name]; ok {
		return r, nil
	}
	return ghx.Repo{}, fmt.Errorf("repos/%s: %w", name, ghx.ErrNotFound)
}

func (f *fakeReader) ListDir(_ context.Context, _, path, ref string) ([]ghx.Entry, error) {
	f.calls = append(f.calls, "ls "+path+"@"+ref)
	return f.dirs[path], nil
}

func (f *fakeReader) ReadFile(_ context.Context, _, path, _ string) (string, error) {
	f.calls = append(f.calls, "read "+path)
	if s, ok := f.files[path]; ok {
		return s, nil
	}
	return "", ghx.ErrNotFound
}

func (f *fakeReader) RecentCommitSubjects(context.Context, string, string, int) ([]string, error) {
	return f.commits, nil
}

func entry(path, typ string) ghx.Entry {
	name := path[strings.LastIndex(path, "/")+1:]
	return ghx.Entry{Name: name, Path: path, Type: typ}
}

func TestBindDraftsProfile(t *testing.T) {
	f := &fakeReader{
		repos: map[string]ghx.Repo{"example/Demo": {FullName: "example/Demo", DefaultBranch: "trunk"}},
		dirs: map[string][]ghx.Entry{
			"":        {entry(".github", "dir"), entry("README.md", "file"), entry("AGENTS.md", "file"), entry("go.mod", "file")},
			".github": {entry(".github/CONTRIBUTING.md", "file"), entry(".github/pull_request_template.md", "file"), entry(".github/CODEOWNERS", "file")},
		},
		files: map[string]string{
			".github/CONTRIBUTING.md": claimGuide,
			"AGENTS.md":               "Agents must follow CONTRIBUTING.",
			"README.md":               "# Demo",
			".github/CODEOWNERS":      "# owners\n* @example/core\n/docs/ @example/docs\n",
		},
		commits: []string{"fix: a", "feat(x): b"},
	}
	d, err := Bind(context.Background(), f, "example/Demo", Options{Login: "your-github-login", Workdir: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	p := d.Profile
	if p.ID != "demo" || p.DefaultBranch != "trunk" || p.Claim.Mode != profiles.ClaimComment || p.Claim.StaleTakeoverHours != 24 ||
		p.Update != "merge" || p.ForcePush || p.PRTemplate != ".github/pull_request_template.md" || p.Commit != "conventional" || p.Language != "en" {
		t.Fatalf("%+v", p)
	}
	if len(p.Verify) == 0 || p.Verify[0] != "scripts/ci/server.sh" {
		t.Fatalf("verify=%v", p.Verify)
	}
	if d.Fork.Exists || d.Fork.Command != "gh repo fork example/Demo --clone=false --remote=false" {
		t.Fatalf("fork=%+v", d.Fork)
	}
	if d.Checkout != "/work/example/Demo" {
		t.Fatalf("checkout=%s", d.Checkout)
	}
	ev := strings.Join(d.Evidence, "\n")
	for _, want := range []string{"CODEOWNERS: .github/CODEOWNERS has 2 rule(s)", "forbids force-pushing", "defaultBranch=trunk"} {
		if !strings.Contains(ev, want) && !strings.Contains(strings.ToLower(ev), want) {
			t.Errorf("evidence missing %q:\n%s", want, ev)
		}
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "ls ") && !strings.HasSuffix(c, "@trunk") {
			t.Fatalf("listed without the default branch: %s", c)
		}
	}
}

func TestBindFindsExistingFork(t *testing.T) {
	parent := &struct {
		FullName string `json:"full_name"`
	}{FullName: "example/demo"}
	f := &fakeReader{repos: map[string]ghx.Repo{
		"example/demo":           {FullName: "example/demo", DefaultBranch: "main"},
		"your-github-login/demo": {FullName: "your-github-login/demo", Fork: true, Parent: parent, SSHURL: "git@github.com:your-github-login/demo.git"},
	}}
	d, err := Bind(context.Background(), f, "example/demo", Options{Login: "your-github-login"})
	if err != nil {
		t.Fatal(err)
	}
	if !d.Fork.Exists || d.Profile.Fork != "git@github.com:your-github-login/demo.git" || d.Profile.Claim.Mode != profiles.ClaimNone {
		t.Fatalf("%+v", d)
	}
	if _, err := Bind(context.Background(), f, "-x/y", Options{}); err == nil {
		t.Fatal("invalid upstream accepted")
	}
	if _, err := Bind(context.Background(), f, "example/missing", Options{}); err == nil {
		t.Fatal("missing repo accepted")
	}
}
