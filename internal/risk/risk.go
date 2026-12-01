// Package risk grades what a mistake in an unattended contribution would
// cost: to the upstream project and its users once merged, to the
// maintainers who must decide and review, and to the contributor whose name
// is on the pull request. The pipeline asks a person before risky work
// speaks for the user or leaves the machine.
//
// Three levels, most severe first:
//
//   - P0 (high): costly if wrong once merged (security, credentials,
//     permissions, data formats and migrations, protocols and
//     compatibility); decides for the maintainers (public APIs, options and
//     defaults, dependencies, CI, release and build, CODEOWNERS, contribution
//     rules and agent instructions, the paths a project calls its core, an
//     approach the issue leaves open); or hard to review (large,
//     cross-module, a refactor).
//   - P1 (low): changes the project's behavior exactly where the issue asks,
//     in one place, proven by tests, easy to verify; nothing P0 applies.
//   - P2 (none): does not change the project's behavior: only tests, test
//     data, documentation or comments.
//
// A level is assessed from the triage agent's judgement and raised by
// deterministic signals (issue labels, planned paths, size), then raised again
// from the actual diff before submit. Levels only ever go up.
package risk

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// Level is P0, P1 or P2.
type Level string

// The levels.
const (
	High Level = "P0"
	Low  Level = "P1"
	None Level = "P2"
)

// Levels lists the levels, most severe first.
var Levels = []Level{High, Low, None}

// Valid reports whether l is one of the levels.
func Valid(l Level) bool { return l == High || l == Low || l == None }

// severity orders levels: higher is more dangerous. An unknown level counts
// as the most severe, so missing data never relaxes a check.
func severity(l Level) int {
	switch l {
	case None:
		return 0
	case Low:
		return 1
	default:
		return 2
	}
}

// Max returns the more severe of a and b. An empty level is ignored, so
// Max("", x) is x.
func Max(a, b Level) Level {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	case severity(b) > severity(a):
		return b
	}
	return a
}

// AtLeast reports whether l is at least as severe as min. An empty or
// unknown l counts as P0.
func AtLeast(l, min Level) bool { return severity(l) >= severity(min) }

// Label describes a level for people.
func Label(l Level) string {
	switch l {
	case High:
		return "P0 (high risk)"
	case Low:
		return "P1 (low risk)"
	case None:
		return "P2 (no risk)"
	}
	return "unknown risk (treated as P0)"
}

// Assessment is a level with the reasons that set it.
type Assessment struct {
	Level   Level
	Reasons []string
}

// Raise moves a to at least l, recording why.
func (a *Assessment) Raise(l Level, why string) { a.raise(l, why) }

// raise moves a to at least l, recording why when it changes the level or
// adds a P0 reason.
func (a *Assessment) raise(l Level, why string) {
	if why != "" && (a.Level == "" || severity(l) >= severity(a.Level)) {
		a.Reasons = append(a.Reasons, why)
	}
	a.Level = Max(a.Level, l)
}

// Rules are a repository's own risk rules.
type Rules struct {
	// HighPaths are path patterns that make a change P0: a path.Match glob
	// against the whole path or its base name, or a directory prefix ending
	// in "/".
	HighPaths []string
}

// Validate checks the patterns.
func (r Rules) Validate() error {
	for _, p := range r.HighPaths {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("risk.highPaths: empty pattern")
		}
		if strings.HasSuffix(p, "/") {
			continue
		}
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("risk.highPaths: bad pattern %q: %v", p, err)
		}
	}
	return nil
}

// Size limits for a diff above which a change counts as large (P0): lines
// added plus deleted, and files, both outside tests and docs.
const (
	LargeLines = 400
	LargeFiles = 15
)

// FileStat is one file of a diff.
type FileStat struct {
	Path    string
	Added   int
	Deleted int
}

// Diff grades a diff: P2 when it only touches tests and docs, P0 when it
// touches a high-risk path or is large, P1 otherwise.
func Diff(files []FileStat, r Rules) Assessment {
	var a Assessment
	if len(files) == 0 {
		return Assessment{Level: None, Reasons: []string{"diff: no files changed"}}
	}
	lines, code := 0, 0
	var high []string
	for _, f := range files {
		if r.skipped(f.Path) {
			continue
		}
		code++
		lines += f.Added + f.Deleted
		if why := r.highPath(f.Path); why != "" {
			high = append(high, f.Path+" ("+why+")")
		}
	}
	switch {
	case code == 0:
		a.raise(None, "diff: only tests and docs")
	default:
		a.raise(Low, fmt.Sprintf("diff: changes the project's code in %d file(s)", code))
	}
	for i, h := range high {
		if i == 5 {
			a.raise(High, fmt.Sprintf("diff: %d more high-risk paths", len(high)-5))
			break
		}
		a.raise(High, "diff: "+h)
	}
	if lines > LargeLines || code > LargeFiles {
		a.raise(High, fmt.Sprintf("diff: large change, hard to review (%d lines in %d code files)", lines, code))
	}
	return a
}

// Plan raises a from what triage knows before any code is written: the
// issue's labels, the paths the agent plans to change and its size estimate.
// Planned paths can only raise the level; a test-only plan proves nothing
// until the diff shows it.
func Plan(a Assessment, labels, planned []string, size string, r Rules) Assessment {
	for _, l := range labels {
		if why := highLabel(l); why != "" {
			a.raise(High, fmt.Sprintf("issue label %q (%s)", l, why))
		}
	}
	n := 0
	for _, p := range planned {
		p = cleanPlanned(p)
		if p == "" || r.skipped(p) {
			continue
		}
		if why := r.highPath(p); why != "" {
			if n++; n <= 5 {
				a.raise(High, "planned change in "+p+" ("+why+")")
			}
		}
	}
	if size == "L" {
		a.raise(High, "triage size L (large or cross-cutting)")
	}
	return a
}

// cleanPlanned turns a triage location such as "internal/x/y.go:42 (func
// Foo)" into a path. Only a line suffix and a " (...)" or " - ..."
// description are removed: paths may contain spaces and parentheses, as in
// "app/(admin)/auth/session.ts:42".
func cleanPlanned(p string) string {
	p = strings.TrimSpace(p)
	for _, sep := range []string{" (", " - ", " — ", "\t"} {
		if i := strings.Index(p, sep); i >= 0 {
			p = p[:i]
		}
	}
	p = strings.Trim(strings.TrimSpace(p), "`'\"")
	p = lineSuffix.ReplaceAllString(p, "")
	return strings.TrimPrefix(p, "./")
}

// lineSuffix matches ":42", ":42-50", ":42:7" or "#L42" at the end.
var lineSuffix = regexp.MustCompile(`(:\d+(-\d+)?(:\d+)?|#L\d+(-L?\d+)?)$`)

var highLabels = []struct{ word, why string }{
	{"security", "security"}, {"vulnerab", "security"}, {"cve", "security"},
	{"breaking", "breaking change"}, {"migration", "data migration"},
	{"data loss", "data loss"}, {"data-loss", "data loss"}, {"privacy", "privacy"},
}

func highLabel(label string) string {
	l := strings.ToLower(label)
	for _, h := range highLabels {
		if strings.Contains(l, h.word) {
			return h.why
		}
	}
	return ""
}

// TestOrDoc reports whether a path is a test, test data or documentation.
// Files a system runs or reads as rules (CI workflows, build and dependency
// files, CODEOWNERS, contribution rules, agent instructions) are neither,
// whatever they are named.
func TestOrDoc(p string) bool { return isTest(p) || isDoc(p) }

// isTest reports whether a path is a test or test data.
func isTest(p string) bool {
	orig := path.Base(strings.TrimPrefix(p, "./"))
	p = strings.ToLower(strings.TrimPrefix(p, "./"))
	if executedConfig(p) != "" {
		return false
	}
	base := path.Base(p)
	for _, seg := range strings.Split(path.Dir(p), "/") {
		switch seg {
		case "test", "tests", "__tests__", "testdata", "fixtures", "__fixtures__", "__snapshots__", "spec":
			return true
		}
	}
	stem := strings.TrimSuffix(base, path.Ext(base))
	// JVM and Swift test classes are named FooTest or FooTests: matched on the
	// original case, so Contest.java is not a test.
	origStem := strings.TrimSuffix(orig, path.Ext(orig))
	jvm := strings.HasSuffix(base, ".java") || strings.HasSuffix(base, ".kt") || strings.HasSuffix(base, ".swift")
	switch {
	case strings.HasSuffix(stem, "_test"), strings.HasSuffix(stem, ".test"), strings.HasSuffix(stem, ".spec"),
		strings.HasSuffix(stem, "_spec"), strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py"),
		jvm && (strings.HasSuffix(origStem, "Test") || strings.HasSuffix(origStem, "Tests")):
		return true
	}
	switch path.Ext(base) {
	case ".golden", ".snap":
		return true
	}
	return false
}

// isDoc reports whether a path is documentation.
func isDoc(p string) bool {
	p = strings.ToLower(strings.TrimPrefix(p, "./"))
	if executedConfig(p) != "" {
		return false
	}
	for _, seg := range strings.Split(path.Dir(p), "/") {
		if seg == "docs" || seg == "doc" {
			return true
		}
	}
	switch path.Ext(p) {
	case ".md", ".mdx", ".rst", ".adoc":
		return true
	}
	return false
}

// skipped reports whether a path does not count as the project's code: a
// test always, a doc unless the repository lists it as high risk.
func (r Rules) skipped(p string) bool {
	return isTest(p) || isDoc(p) && r.repoHigh(p) == ""
}

var buildFiles = map[string]string{
	"go.mod": "dependencies", "go.sum": "dependencies", "package.json": "dependencies", "package-lock.json": "dependencies",
	"yarn.lock": "dependencies", "pnpm-lock.yaml": "dependencies", "bun.lockb": "dependencies", "cargo.toml": "dependencies",
	"cargo.lock": "dependencies", "bun.lock": "dependencies", "codeowners": "review ownership",
	"agents.md": "agent instructions", "agents.override.md": "agent instructions", "claude.md": "agent instructions",
	"gemini.md": "agent instructions", "contributing.md": "contribution rules",
	".cursorrules": "agent instructions", ".windsurfrules": "agent instructions", "pyproject.toml": "dependencies", "poetry.lock": "dependencies", "uv.lock": "dependencies",
	"pipfile": "dependencies", "pipfile.lock": "dependencies", "gemfile": "dependencies", "gemfile.lock": "dependencies",
	"pom.xml": "dependencies", "build.gradle": "dependencies", "build.gradle.kts": "dependencies", "settings.gradle": "dependencies",
	"podfile": "dependencies", "podfile.lock": "dependencies", "package.swift": "dependencies", "package.resolved": "dependencies",
	"makefile": "build", "dockerfile": "build", "justfile": "build", ".gitlab-ci.yml": "CI", ".travis.yml": "CI",
}

// executedConfig says why a lower-case path is configuration a system runs
// (CI, build, dependencies), or "".
func executedConfig(lower string) string {
	base := path.Base(lower)
	switch {
	case strings.HasPrefix(lower, ".github/"), strings.HasPrefix(lower, ".circleci/"), strings.HasPrefix(lower, ".buildkite/"):
		return "CI"
	case strings.HasPrefix(base, "dockerfile"), strings.HasSuffix(base, ".dockerfile"), strings.HasPrefix(base, ".goreleaser"):
		return "build"
	case strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"):
		return "dependencies"
	}
	return buildFiles[base]
}

var highWords = map[string]string{
	"auth": "security", "oauth": "security", "authn": "security", "authz": "security", "security": "security",
	"crypto": "security", "secret": "security", "secrets": "security", "credential": "security", "credentials": "security",
	"permission": "permissions", "permissions": "permissions", "acl": "permissions", "rbac": "permissions",
	"password": "security", "passwd": "security", "keychain": "security", "sandbox": "security",
	"migration": "data migration", "migrations": "data migration", "migrate": "data migration",
	"schema": "schema", "billing": "billing", "payment": "billing", "payments": "billing",
}

// highPath says why a path is high risk, or "".
func (r Rules) highPath(p string) string {
	if why := r.repoHigh(p); why != "" {
		return why
	}
	return builtinHigh(p)
}

// repoHigh says why the repository's rules make a path high risk, or "".
func (r Rules) repoHigh(p string) string {
	p = strings.TrimPrefix(p, "./")
	for _, pat := range r.HighPaths {
		if strings.HasSuffix(pat, "/") {
			if strings.HasPrefix(p, pat) {
				return "repository high-risk path " + pat
			}
			continue
		}
		if ok, _ := path.Match(pat, p); ok {
			return "repository high-risk path " + pat
		}
		if ok, _ := path.Match(pat, path.Base(p)); ok && !strings.Contains(pat, "/") {
			return "repository high-risk path " + pat
		}
	}
	return ""
}

// builtinHigh says why a path is high risk by the built-in rules, or "".
func builtinHigh(p string) string {
	lower := strings.ToLower(strings.TrimPrefix(p, "./"))
	base := path.Base(lower)
	if why := executedConfig(lower); why != "" {
		return why
	}
	switch path.Ext(base) {
	case ".sql", ".proto", ".graphql", ".avsc", ".thrift":
		return "schema"
	case ".pem", ".key", ".crt", ".p12", ".entitlements":
		return "security"
	}
	for _, w := range strings.FieldsFunc(lower, func(c rune) bool { return c == '/' || c == '_' || c == '-' || c == '.' }) {
		if why, ok := highWords[w]; ok {
			return why
		}
	}
	return ""
}
