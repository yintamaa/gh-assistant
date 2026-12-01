// Package profiles holds per-repository rules: claim protocol, commit and
// PR format, verify commands and scan hints. There are no built-in profiles:
// a repository is bound by drafting a profile from its own docs on top of
// Defaults (see package bind), and examples/profiles has real-world samples.
package profiles

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/template"

	"github.com/yintamaa/gh-assistant/internal/risk"
)

// Claim modes.
const (
	ClaimComment  = "comment"  // must post a claim comment before implementing
	ClaimOptional = "optional" // claim comment is courteous but not required
	ClaimNone     = "none"     // never comment to claim
)

// Claim describes how an issue is claimed.
type Claim struct {
	Mode               string `json:"mode"`
	Template           string `json:"template"`
	RenewHours         int    `json:"renewHours"`
	StaleTakeoverHours int    `json:"staleTakeoverHours"`
}

// Scan holds scoring hints and candidate filters.
type Scan struct {
	Paths    []string `json:"paths"`
	Keywords []string `json:"keywords"`
	// MaxAgeHours: watch only reports issues created within this many hours
	// as new candidates, so older issues sliding into the listing window are
	// not mistaken for new ones. 0 disables the limit.
	MaxAgeHours int `json:"maxAgeHours"`
	// SkipScopes excludes issues titled like a Conventional Commit,
	// "type(scope): ...", when any scope segment (split on "," and "/") is
	// listed, case-insensitively. Use it for areas you do not work on.
	SkipScopes []string `json:"skipScopes,omitempty"`
	// BatchSize and BatchMinutes exclude batches: BatchSize or more issues
	// by one author, each opened within BatchMinutes of the previous one,
	// are usually planned work. BatchSize 0 disables the filter.
	BatchSize    int `json:"batchSize"`
	BatchMinutes int `json:"batchMinutes"`
}

// Scan defaults.
const (
	DefaultMaxAgeHours  = 6
	DefaultBatchSize    = 3
	DefaultBatchMinutes = 15
)

// Labels describes label requirements and permissions.
type Labels struct {
	Needs  []string `json:"needs"`
	CanAdd bool     `json:"canAdd"`
}

// Profile is one upstream repository's rules.
type Profile struct {
	ID       string `json:"id"`
	Upstream string `json:"upstream"`
	// Fork is the push URL; empty derives it from the viewer's login.
	Fork       string `json:"fork,omitempty"`
	ForkRemote string `json:"forkRemote"`
	// Checkout overrides the default <workdir>/<owner>/<name>.
	Checkout      string   `json:"checkout,omitempty"`
	DefaultBranch string   `json:"defaultBranch"`
	Claim         Claim    `json:"claim"`
	Update        string   `json:"update"`
	ForcePush     bool     `json:"forcePush"`
	Language      string   `json:"language"`
	Commit        string   `json:"commit"`
	PRTemplate    string   `json:"prTemplate,omitempty"`
	Verify        []string `json:"verify"`
	Scan          Scan     `json:"scan"`
	Labels        Labels   `json:"labels"`
	// Maintainers adds logins treated as maintainers on top of GitHub's
	// OWNER/MEMBER/COLLABORATOR author association.
	Maintainers []string `json:"maintainers,omitempty"`
	// Risk holds the repository's own risk rules on top of the built-in
	// ones (internal/risk).
	Risk *Risk `json:"risk,omitempty"`
}

// Risk is a repository's risk rules.
type Risk struct {
	// HighPaths make a change P0 (high risk): a glob matched against the
	// whole path or its base name, or a directory prefix ending in "/", e.g.
	// the paths a project calls its core.
	HighPaths []string `json:"highPaths,omitempty"`
}

// RiskRules returns the profile's rules for internal/risk.
func (p Profile) RiskRules() risk.Rules {
	if p.Risk == nil {
		return risk.Rules{}
	}
	return risk.Rules{HighPaths: p.Risk.HighPaths}
}

// DefaultClaimTemplate is used when a repository asks for a claim comment
// but does not prescribe its format.
const DefaultClaimTemplate = "Claim: {{.Summary}}\nPlan: {{.Plan}}\nAgent: yes ({{.Machine}} / {{.Branch}})"

// Defaults returns the safe profile for a repository nothing else is known
// about: no claim comments, merge the base branch, never force-push, English,
// Conventional Commits.
func Defaults(id, upstream string) Profile {
	return Profile{
		ID:            id,
		Upstream:      upstream,
		ForkRemote:    "fork",
		DefaultBranch: "main",
		Claim:         Claim{Mode: ClaimNone, Template: DefaultClaimTemplate},
		Update:        "merge",
		ForcePush:     false,
		Language:      "en",
		Commit:        "conventional",
		Scan:          Scan{MaxAgeHours: DefaultMaxAgeHours, BatchSize: DefaultBatchSize, BatchMinutes: DefaultBatchMinutes},
	}
}

var nonIDRe = regexp.MustCompile(`[^a-z0-9_-]+`)

// IDFor derives a profile ID from "owner/name": the lowercased name.
func IDFor(upstream string) string {
	_, name, _ := strings.Cut(upstream, "/")
	id := strings.Trim(nonIDRe.ReplaceAllString(strings.ToLower(name), "-"), "-_")
	if id == "" {
		return "repo"
	}
	return id
}

// Parse decodes one profile on top of Defaults. Fields present replace the
// default, nested objects merge field by field, arrays replace. Unknown fields
// are rejected to catch typos. upstream is required.
func Parse(id string, data []byte) (Profile, error) {
	var probe struct {
		Upstream string `json:"upstream"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return Profile{}, fmt.Errorf("profile %s: %w", id, err)
	}
	if probe.Upstream == "" {
		return Profile{}, fmt.Errorf("profile %s: upstream is required", id)
	}
	p := Defaults(id, probe.Upstream)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Profile{}, fmt.Errorf("profile %s: %w", id, err)
	}
	if p.ID == "" {
		p.ID = id
	}
	if p.ID != id {
		return Profile{}, fmt.Errorf("profile %s: id %q does not match its key", id, p.ID)
	}
	if p.ForkRemote == "" {
		p.ForkRemote = "fork"
	}
	return p, nil
}

// FromConfig parses every configured profile.
func FromConfig(entries map[string]json.RawMessage) (map[string]Profile, error) {
	out := make(map[string]Profile, len(entries))
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p, err := Parse(id, entries[id])
		if err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, nil
}

var upstreamRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// ValidUpstream reports whether s looks like "owner/name".
func ValidUpstream(s string) bool { return upstreamRe.MatchString(s) && !strings.HasPrefix(s, "-") }

// Validate checks a profile for values the pipeline relies on.
func (p Profile) Validate() error {
	var errs []string
	if !idRe.MatchString(p.ID) {
		errs = append(errs, fmt.Sprintf("id %q must be lowercase letters, digits, - or _", p.ID))
	}
	if !ValidUpstream(p.Upstream) {
		errs = append(errs, fmt.Sprintf("upstream %q must be owner/name", p.Upstream))
	}
	if p.DefaultBranch == "" || strings.HasPrefix(p.DefaultBranch, "-") {
		errs = append(errs, "defaultBranch is required")
	}
	switch p.Claim.Mode {
	case ClaimComment, ClaimOptional:
		if strings.TrimSpace(p.Claim.Template) == "" {
			errs = append(errs, "claim.template is required when claim.mode is "+p.Claim.Mode)
		} else if _, err := template.New("claim").Option("missingkey=error").Parse(p.Claim.Template); err != nil {
			errs = append(errs, "claim.template: "+err.Error())
		}
	case ClaimNone:
	default:
		errs = append(errs, fmt.Sprintf("claim.mode %q must be comment, optional or none", p.Claim.Mode))
	}
	if p.Claim.RenewHours < 0 || p.Claim.StaleTakeoverHours < 0 {
		errs = append(errs, "claim hours must not be negative")
	}
	if p.Claim.RenewHours > 0 && p.Claim.StaleTakeoverHours > 0 && p.Claim.RenewHours >= p.Claim.StaleTakeoverHours {
		errs = append(errs, "claim.renewHours must be below staleTakeoverHours, or the claim can go stale before renewal")
	}
	if err := p.RiskRules().Validate(); err != nil {
		errs = append(errs, err.Error())
	}
	if p.Scan.MaxAgeHours < 0 || p.Scan.BatchSize < 0 || p.Scan.BatchMinutes < 0 {
		errs = append(errs, "scan.maxAgeHours, scan.batchSize and scan.batchMinutes must not be negative")
	}
	if p.Scan.BatchSize == 1 {
		errs = append(errs, "scan.batchSize must be 0 (off) or at least 2")
	}
	if p.Scan.BatchSize > 0 && p.Scan.BatchMinutes == 0 {
		errs = append(errs, "scan.batchMinutes must be positive when scan.batchSize is set")
	}
	for _, s := range p.Scan.SkipScopes {
		if strings.TrimSpace(s) == "" || strings.ContainsAny(s, ",/()") {
			errs = append(errs, fmt.Sprintf("scan.skipScopes: %q must be one non-empty scope segment", s))
		}
	}
	switch p.Update {
	case "merge":
	case "rebase":
		if !p.ForcePush {
			errs = append(errs, "update=rebase needs forcePush=true to push the rewritten branch")
		}
	default:
		errs = append(errs, fmt.Sprintf("update %q must be merge or rebase", p.Update))
	}
	if p.Language != "en" && p.Language != "zh" {
		errs = append(errs, fmt.Sprintf("language %q must be en or zh", p.Language))
	}
	if p.ForkRemote == "" || strings.HasPrefix(p.ForkRemote, "-") || p.ForkRemote == "origin" {
		errs = append(errs, "forkRemote must be set and must not be origin (origin is upstream)")
	}
	if strings.HasPrefix(p.PRTemplate, "/") || strings.Contains(p.PRTemplate, "..") {
		errs = append(errs, "prTemplate must be a path inside the repository")
	}
	if len(errs) > 0 {
		return fmt.Errorf("profile %s: %s", p.ID, strings.Join(errs, "; "))
	}
	return nil
}

// Owner returns the owner part of Upstream.
func (p Profile) Owner() string {
	owner, _, _ := strings.Cut(p.Upstream, "/")
	return owner
}

// Name returns the repository name part of Upstream.
func (p Profile) Name() string {
	_, name, _ := strings.Cut(p.Upstream, "/")
	return name
}

// ForkURL returns the configured fork, or one derived from the GitHub login.
func (p Profile) ForkURL(login string) string {
	if p.Fork != "" {
		return p.Fork
	}
	if login == "" {
		return ""
	}
	return fmt.Sprintf("git@github.com:%s/%s.git", login, p.Name())
}

// CheckoutDir is the local clone: Checkout if set, else
// <workdir>/<owner>/<name>.
func (p Profile) CheckoutDir(workdir string) string {
	dir := ""
	switch {
	case p.Checkout != "":
		dir = ExpandHome(p.Checkout)
	case workdir == "" || p.Owner() == "" || p.Name() == "":
		return ""
	default:
		dir = filepath.Join(ExpandHome(workdir), p.Owner(), p.Name())
	}
	// Relative paths would resolve differently for git commands run inside
	// the checkout; always work with absolute ones.
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// WorktreeDir is the per-issue worktree beside the checkout:
// <checkout>-<issue>.
func (p Profile) WorktreeDir(workdir string, issue int) string {
	checkout := p.CheckoutDir(workdir)
	if checkout == "" {
		return ""
	}
	return fmt.Sprintf("%s-%d", checkout, issue)
}

// ClaimVars are the fields available to the claim template.
type ClaimVars struct {
	Summary string
	Plan    string
	ETA     string
	Machine string
	Branch  string
	Issue   int
	Agent   string
}

// RenderClaim renders the claim template; unknown fields are errors.
func (p Profile) RenderClaim(v ClaimVars) (string, error) {
	if p.Claim.Mode == ClaimNone {
		return "", nil
	}
	t, err := template.New("claim").Option("missingkey=error").Parse(p.Claim.Template)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("render claim for %s: %w", p.ID, err)
	}
	return b.String(), nil
}

// ExpandHome expands a leading "~/".
func ExpandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
	}
	return path
}
