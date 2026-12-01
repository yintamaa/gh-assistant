package risk

import (
	"strings"
	"testing"
)

func TestMaxAndAtLeast(t *testing.T) {
	cases := []struct{ a, b, want Level }{
		{None, Low, Low}, {Low, None, Low}, {High, Low, High}, {"", None, None}, {Low, "", Low}, {None, None, None},
	}
	for _, c := range cases {
		if got := Max(c.a, c.b); got != c.want {
			t.Errorf("Max(%q, %q) = %q, want %q", c.a, c.b, got, c.want)
		}
	}
	if !AtLeast("", High) || !AtLeast("P9", High) {
		t.Error("an unknown level must count as P0")
	}
	if AtLeast(None, Low) || !AtLeast(Low, Low) || !AtLeast(High, Low) {
		t.Error("AtLeast ordering")
	}
}

func TestTestOrDoc(t *testing.T) {
	yes := []string{"internal/x/x_test.go", "web/src/a.test.tsx", "web/src/a.spec.ts", "tests/unit/foo.py", "pkg/test_util.py",
		"server/testdata/golden.json", "docs/design.md", "README.md", "a/b/__snapshots__/x.snap", "app/FooTests.swift", "x/y.golden"}
	no := []string{"internal/x/x.go", "web/src/testing.ts", "cmd/main.go", "contest/app.go", "Makefile", "src/latest.ts",
		"src/main/java/Contest.java", ".github/workflows/integration_test.yml", "tests/requirements.txt", "docs/Dockerfile"}
	for _, p := range yes {
		if !TestOrDoc(p) {
			t.Errorf("TestOrDoc(%q) = false", p)
		}
	}
	for _, p := range no {
		if TestOrDoc(p) {
			t.Errorf("TestOrDoc(%q) = true", p)
		}
	}
}

func TestDiffLevels(t *testing.T) {
	var r Rules
	cases := []struct {
		name  string
		files []FileStat
		want  Level
		why   string
	}{
		{"tests only", []FileStat{{"a/a_test.go", 20, 3}, {"docs/x.md", 2, 1}}, None, "only tests and docs"},
		{"code", []FileStat{{"a/a.go", 10, 2}, {"a/a_test.go", 30, 0}}, Low, "changes the project's code in 1 file"},
		{"ci", []FileStat{{".github/workflows/ci.yml", 1, 1}}, High, "CI"},
		{"deps", []FileStat{{"go.mod", 1, 1}, {"a/a.go", 1, 0}}, High, "dependencies"},
		{"auth", []FileStat{{"server/internal/auth/session.go", 4, 1}}, High, "security"},
		{"auth test only", []FileStat{{"server/internal/auth/session_test.go", 40, 1}}, None, "only tests"},
		{"migration", []FileStat{{"db/migrations/0042_add.sql", 9, 0}}, High, "schema"},
		{"large", []FileStat{{"a/a.go", 300, 150}}, High, "large change"},
		{"many files", manyFiles(16), High, "large change"},
		{"author is not auth", []FileStat{{"web/src/author.ts", 3, 1}}, Low, "project's code"},
		{"a workflow named like a test", []FileStat{{".github/workflows/integration_test.yml", 2, 0}}, High, "CI"},
		{"core test stays a test", []FileStat{{"server/internal/auth/x_test.go", 2, 0}}, None, "only tests"},
		{"codeowners in docs", []FileStat{{"docs/CODEOWNERS", 1, 0}}, High, "review ownership"},
		{"agent instructions", []FileStat{{"AGENTS.md", 3, 0}}, High, "agent instructions"},
		{"bun text lockfile", []FileStat{{"bun.lock", 3, 3}}, High, "dependencies"},
	}
	for _, c := range cases {
		a := Diff(c.files, r)
		if a.Level != c.want || !strings.Contains(strings.Join(a.Reasons, "; "), c.why) {
			t.Errorf("%s: %s %v, want %s with %q", c.name, a.Level, a.Reasons, c.want, c.why)
		}
	}
}

func manyFiles(n int) []FileStat {
	var out []FileStat
	for i := 0; i < n; i++ {
		out = append(out, FileStat{Path: "pkg/f" + string(rune('a'+i)) + ".go", Added: 1})
	}
	return out
}

func TestRepositoryHighPaths(t *testing.T) {
	r := Rules{HighPaths: []string{"server/internal/assistant/", "*.pb.go", "schema/core-paths.txt"}}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"server/internal/assistant/tools.go", "api/x.pb.go", "schema/core-paths.txt"} {
		if a := Diff([]FileStat{{p, 1, 1}}, r); a.Level != High || !strings.Contains(a.Reasons[len(a.Reasons)-1], "repository high-risk path") {
			t.Errorf("%s: %s %v", p, a.Level, a.Reasons)
		}
	}
	if a := Diff([]FileStat{{"server/internal/hub/x.go", 1, 1}}, r); a.Level != Low {
		t.Errorf("unlisted path: %s", a.Level)
	}
	if err := (Rules{HighPaths: []string{"["}}).Validate(); err == nil {
		t.Error("a bad glob must be refused")
	}
}

func TestPlanOnlyRaises(t *testing.T) {
	var r Rules
	base := Assessment{Level: None, Reasons: []string{"triage: only a test is flaky"}}
	if got := Plan(base, []string{"bug", "tests"}, []string{"internal/x/x_test.go:42"}, "S", r); got.Level != None {
		t.Errorf("plain plan raised to %s: %v", got.Level, got.Reasons)
	}
	got := Plan(base, []string{"Security"}, nil, "S", r)
	if got.Level != High || !strings.Contains(strings.Join(got.Reasons, ";"), `label "Security"`) {
		t.Errorf("security label: %s %v", got.Level, got.Reasons)
	}
	got = Plan(base, nil, []string{"`.github/workflows/release.yml` (job build)"}, "S", r)
	if got.Level != High || !strings.Contains(strings.Join(got.Reasons, ";"), ".github/workflows/release.yml") {
		t.Errorf("planned CI path: %s %v", got.Level, got.Reasons)
	}
	if got := Plan(base, nil, nil, "L", r); got.Level != High {
		t.Errorf("size L: %s", got.Level)
	}
	high := Assessment{Level: High, Reasons: []string{"triage: changes the token format"}}
	if got := Plan(high, nil, []string{"docs/x.md"}, "S", r); got.Level != High {
		t.Error("a plan never lowers the level")
	}
}

func TestCleanPlanned(t *testing.T) {
	cases := map[string]string{
		"internal/x/y.go:42 (func Foo)":  "internal/x/y.go",
		"app/(admin)/auth/session.ts:42": "app/(admin)/auth/session.ts",
		"`My App/go.mod`":                "My App/go.mod",
		"./cmd/main.go:10-20":            "cmd/main.go",
		"web/src/a.ts#L5 - the handler":  "web/src/a.ts",
		"server/x.go:12:3":               "server/x.go",
	}
	for in, want := range cases {
		if got := cleanPlanned(in); got != want {
			t.Errorf("cleanPlanned(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Plan(Assessment{Level: None}, nil, []string{"app/(admin)/auth/session.ts:42"}, "S", Rules{}); got.Level != High {
		t.Errorf("a planned auth path with parentheses: %s %v", got.Level, got.Reasons)
	}
}

func TestRepositoryPathsBeatDocsButNotTests(t *testing.T) {
	r := Rules{HighPaths: []string{"docs/site/src/", "server/core/"}}
	if a := Diff([]FileStat{{"docs/site/src/router.ts", 3, 1}}, r); a.Level != High {
		t.Errorf("a listed path under docs/: %s %v", a.Level, a.Reasons)
	}
	if a := Diff([]FileStat{{"server/core/x_test.go", 3, 1}}, r); a.Level != None {
		t.Errorf("a test under a listed path: %s %v", a.Level, a.Reasons)
	}
	for _, p := range []string{"CONTRIBUTING.md", "AGENTS.override.md"} {
		if a := Diff([]FileStat{{p, 1, 0}}, Rules{}); a.Level != High {
			t.Errorf("%s: %s %v", p, a.Level, a.Reasons)
		}
	}
}
