// Package plan builds a job plan for one issue: pinned Executions per role,
// worktree, branch, rendered claim text, verify commands and PR template.
// Building a plan has no side effects; executing one is phase 2.
package plan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/scan"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// ErrNotImplemented is returned by Execute in phase 1.
var ErrNotImplemented = errors.New("run without --dry-run is not implemented in phase 1")

// Target is "<repo>#<issue>".
type Target struct {
	Repo  string
	Issue int
}

// ParseTarget accepts "persona#123" or "nwverse/persona#123" and maps it to
// a profile ID.
func ParseTarget(s string, profs map[string]profiles.Profile) (Target, error) {
	repo, num, ok := strings.Cut(strings.TrimSpace(s), "#")
	n, err := strconv.Atoi(num)
	if !ok || repo == "" || err != nil || n <= 0 {
		return Target{}, fmt.Errorf("target %q must look like <repo>#<issue>", s)
	}
	if _, ok := profs[repo]; ok {
		return Target{Repo: repo, Issue: n}, nil
	}
	for id, p := range profs {
		if strings.EqualFold(p.Upstream, repo) {
			return Target{Repo: id, Issue: n}, nil
		}
	}
	return Target{}, fmt.Errorf("no profile for %q", repo)
}

// RolePlan is one role's resolved pool.
type RolePlan struct {
	Role    string             `json:"role"`
	Pool    string             `json:"pool"`
	Entries []agents.PoolEntry `json:"entries"`
	Pinned  *agents.Execution  `json:"pinned,omitempty"`
}

// Plan is everything run would do for one issue.
type Plan struct {
	Job          state.Job        `json:"job"`
	Roles        []RolePlan       `json:"roles"`
	Profile      profiles.Profile `json:"profile"`
	Checkout     string           `json:"checkout"`
	Author       string           `json:"author,omitempty"`
	ForkURL      string           `json:"forkURL"`
	IssueState   string           `json:"issueState,omitempty"`
	Filters      []string         `json:"filters,omitempty"`
	PRTemplateOK bool             `json:"prTemplateFound"`
	Steps        []string         `json:"steps"`
	Warnings     []string         `json:"warnings,omitempty"`
	Existing     *state.Job       `json:"existingJob,omitempty"`
	ActiveClaims int              `json:"activeClaims"`
	ClaimLimit   int              `json:"claimLimit"`
}

// PoolResolver resolves pool entries against live catalogs.
type PoolResolver interface {
	ResolvePool(ctx context.Context, refs []agents.AgentRef) []agents.PoolEntry
}

// IssueReader reads one issue (read-only).
type IssueReader interface {
	GetIssue(ctx context.Context, upstream string, number int) (ghx.Issue, string, error)
}

// RemoteReader reads git remotes (read-only).
type RemoteReader interface {
	RemoteURL(ctx context.Context, dir, remote string) (string, error)
}

// Inputs collects the dependencies of Build.
type Inputs struct {
	Config   *config.Loaded
	Resolver PoolResolver
	Issues   IssueReader  // optional; nil skips the issue lookup
	Remotes  RemoteReader // optional; nil skips the fork remote check
	Store    state.Store
	Now      time.Time
	Machine  string
	// Login is the viewer's GitHub login (fork URL, own-claim detection).
	Login string
	// Author is "Name <email>" for commits, resolved by the caller.
	Author string
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// branchName is "assistant/<issue>-<ascii slug>".
func branchName(issue int, title string) string {
	slug := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 40 {
		slug = strings.TrimRight(slug[:40], "-")
	}
	if slug == "" {
		return fmt.Sprintf("assistant/%d", issue)
	}
	return fmt.Sprintf("assistant/%d-%s", issue, slug)
}

// activeStages hold a claim: from claim until the job is done.
var activeStages = map[string]bool{"claim": true, "implement": true, "review": true, "submit": true, "babysit": true}

// Build assembles the plan. It reads config, catalogs, local files and
// (optionally) the issue; it writes nothing.
func Build(ctx context.Context, in Inputs, t Target) (*Plan, error) {
	prof, ok := in.Config.Profiles[t.Repo]
	if !ok {
		return nil, fmt.Errorf("no profile %q", t.Repo)
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	checkout := prof.CheckoutDir(in.Config.Workdir())
	p := &Plan{Profile: prof, Checkout: checkout, ForkURL: prof.ForkURL(in.Login), Author: in.Author, ClaimLimit: in.Config.Config.Limits.ActiveClaimsPerRepo}
	job := state.Job{
		Schema: state.SchemaVersion, ID: state.JobID(t.Repo, t.Issue), Repo: t.Repo, Upstream: prof.Upstream, Issue: t.Issue,
		Stage: "triage", Executions: map[string]agents.Execution{}, Fallbacks: map[string][]agents.Execution{},
		Worktree: prof.WorktreeDir(in.Config.Workdir(), t.Issue), Verify: prof.Verify, PRTemplate: prof.PRTemplate, CreatedAt: now, UpdatedAt: now,
	}

	if in.Issues != nil {
		is, st, err := in.Issues.GetIssue(ctx, prof.Upstream, t.Issue)
		if err != nil {
			p.Warnings = append(p.Warnings, "could not read the issue: "+err.Error())
		} else {
			job.Title, p.IssueState = is.Title, st
			if st != "OPEN" {
				p.Warnings = append(p.Warnings, "issue is "+strings.ToLower(st))
			}
			c := scan.Evaluate(t.Repo, prof, is, scan.Options{Now: now, Self: in.Login})
			p.Filters = c.Excluded
			for _, f := range c.Excluded {
				p.Warnings = append(p.Warnings, "scan filter: "+f)
			}
		}
	}
	job.Branch = branchName(t.Issue, job.Title)

	for _, role := range config.Roles {
		refs := in.Config.Pools[role]
		rp := RolePlan{Role: role, Pool: agents.FormatPool(refs)}
		if len(refs) > 0 {
			rp.Entries = in.Resolver.ResolvePool(ctx, refs)
		}
		avail := agents.Available(rp.Entries)
		if len(avail) == 0 {
			p.Warnings = append(p.Warnings, fmt.Sprintf("role %s has no available agent", role))
		} else {
			pinned := avail[0]
			rp.Pinned = &pinned
			job.Executions[role] = pinned
			if len(avail) > 1 {
				job.Fallbacks[role] = avail[1:]
			}
		}
		p.Roles = append(p.Roles, rp)
	}
	if impl, ok := job.Executions["implement"]; ok {
		if rev, ok := job.Executions["review"]; ok && impl.Provider == rev.Provider && impl.Model == rev.Model {
			p.Warnings = append(p.Warnings, "review is pinned to the same agent as implement; it must run in a separate session")
		}
	}
	if len(job.Fallbacks) == 0 {
		job.Fallbacks = nil
	}

	agentDesc := "agent"
	if impl, ok := job.Executions["implement"]; ok {
		agentDesc = impl.String()
	}
	summary := job.Title
	if summary == "" {
		summary = "<issue title>"
	}
	claim, err := prof.RenderClaim(profiles.ClaimVars{
		Summary: summary, Plan: "<written by the triage agent>", ETA: "<estimated by the triage agent>",
		Machine: in.Machine, Branch: job.Branch, Issue: t.Issue, Agent: agentDesc,
	})
	if err != nil {
		return nil, err
	}
	job.ClaimText = claim

	if prof.PRTemplate != "" && checkout != "" {
		if _, err := os.Stat(filepath.Join(checkout, prof.PRTemplate)); err == nil {
			p.PRTemplateOK = true
		} else {
			p.Warnings = append(p.Warnings, "PR template not found in checkout: "+filepath.Join(checkout, prof.PRTemplate))
		}
	}
	if _, err := os.Stat(checkout); err != nil {
		p.Warnings = append(p.Warnings, "checkout missing: "+checkout)
	} else if in.Remotes != nil {
		url, err := in.Remotes.RemoteURL(ctx, checkout, prof.ForkRemote)
		switch {
		case err != nil:
			p.Warnings = append(p.Warnings, fmt.Sprintf("checkout has no %q remote; submit would need it pointing at %s", prof.ForkRemote, p.ForkURL))
		case !sameRemote(url, p.ForkURL):
			p.Warnings = append(p.Warnings, fmt.Sprintf("remote %q is %s, expected %s", prof.ForkRemote, url, p.ForkURL))
		}
	}
	if _, err := os.Stat(job.Worktree); err == nil {
		p.Warnings = append(p.Warnings, "worktree already exists: "+job.Worktree)
	}

	jobs, _ := in.Store.List()
	for _, j := range jobs {
		j := j
		if j.ID == job.ID {
			p.Existing = &j
		}
		if j.Repo == t.Repo && activeStages[j.Stage] {
			p.ActiveClaims++
		}
	}
	if p.Existing != nil {
		p.Warnings = append(p.Warnings, fmt.Sprintf("a job for %s already exists at stage %s; run would resume it", job.ID, p.Existing.Stage))
	}
	if p.ClaimLimit > 0 && p.ActiveClaims >= p.ClaimLimit {
		p.Warnings = append(p.Warnings, fmt.Sprintf("activeClaimsPerRepo limit reached (%d/%d); claim would wait", p.ActiveClaims, p.ClaimLimit))
	}

	p.Job = job
	p.Steps = steps(prof, job, checkout, p.ForkURL)
	return p, nil
}

// sameRemote compares git URLs ignoring scheme and a trailing ".git".
func sameRemote(a, b string) bool {
	norm := func(u string) string {
		u = strings.TrimSuffix(strings.TrimSpace(strings.ToLower(u)), ".git")
		u = strings.TrimPrefix(u, "https://")
		u = strings.TrimPrefix(u, "ssh://")
		u = strings.TrimPrefix(u, "git@")
		return strings.Replace(u, ":", "/", 1)
	}
	return norm(a) == norm(b)
}

func steps(prof profiles.Profile, job state.Job, checkout, fork string) []string {
	s := []string{
		fmt.Sprintf("triage: %s confirms the issue still reproduces in %s and sizes the change", execOr(job, "triage"), checkout),
	}
	switch prof.Claim.Mode {
	case profiles.ClaimComment:
		s = append(s, fmt.Sprintf("claim: comment on %s#%d before implementing; renew every %dh until the PR is open", prof.Upstream, job.Issue, prof.Claim.RenewHours))
	case profiles.ClaimOptional:
		s = append(s, fmt.Sprintf("claim: optional comment on %s#%d", prof.Upstream, job.Issue))
	default:
		s = append(s, "claim: none")
	}
	s = append(s,
		fmt.Sprintf("implement: git worktree add %s -b %s origin/%s; %s writes a failing test first, then the fix", job.Worktree, job.Branch, prof.DefaultBranch, execOr(job, "implement")),
		"verify: "+strings.Join(prof.Verify, " && "),
		fmt.Sprintf("review: %s reviews against %s, loop with implement until clean", execOr(job, "review"), prof.DefaultBranch),
	)
	update := "merge origin/" + prof.DefaultBranch + " (no rebase)"
	if prof.Update == "rebase" {
		update = "rebase on origin/" + prof.DefaultBranch
	}
	push := "push to " + prof.ForkRemote + " (" + fork + ")"
	if !prof.ForcePush {
		push += ", never force-push"
	}
	s = append(s,
		fmt.Sprintf("submit: %s; %s; open PR %s:%s -> %s using %s", update, push, prof.ForkRemote, job.Branch, prof.DefaultBranch, orNone(prof.PRTemplate)),
		"babysit: watch CI, conflicts and review comments until merged or closed",
	)
	return s
}

func execOr(job state.Job, role string) string {
	if e, ok := job.Executions[role]; ok {
		return e.String()
	}
	return "<no " + role + " agent>"
}

func orNone(s string) string {
	if s == "" {
		return "no PR template"
	}
	return s
}

// githubWriter is the only path through which gh-assistant may write to GitHub
// (comments, pushes, pull requests). Phase 1 wires in phase1Writer, which
// refuses every call; ghx additionally refuses write-capable gh/git commands.
type githubWriter interface {
	Comment(ctx context.Context, upstream string, issue int, body string) error
	Push(ctx context.Context, worktree, remote, branch string) error
	OpenPR(ctx context.Context, upstream, head, base, title, body string) (int, error)
}

// phase1Writer refuses all GitHub writes.
type phase1Writer struct{}

func (phase1Writer) Comment(context.Context, string, int, string) error {
	return fmt.Errorf("comment: %w", ghx.ErrWriteRefused)
}

func (phase1Writer) Push(context.Context, string, string, string) error {
	return fmt.Errorf("push: %w", ghx.ErrWriteRefused)
}

func (phase1Writer) OpenPR(context.Context, string, string, string, string, string) (int, error) {
	return 0, fmt.Errorf("open PR: %w", ghx.ErrWriteRefused)
}

// writer returns the GitHub writer for this build. Phase 2 replaces it with
// a real implementation behind intent/receipt records (design §6).
func writer() githubWriter { return phase1Writer{} }

// Execute runs a plan. Phase 1 stops before any stage; any stage added later
// must write through writer(), which refuses in this build.
func Execute(_ context.Context, _ *Plan) error {
	return ErrNotImplemented
}
