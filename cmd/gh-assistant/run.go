package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/plan"
	"github.com/yintamaa/gh-assistant/internal/state"
)

func (a *app) run(ctx context.Context, args []string) error {
	fs := a.newFlags("run")
	dryRun := fs.Bool("dry-run", false, "print the plan without side effects")
	yes := fs.Bool("yes", false, "approve confirm gates (claim, submit) non-interactively")
	until := fs.String("until", "", "stop after this stage (triage, claim, worktree, implement, review, submit, babysit)")
	asJSON := fs.Bool("json", false, "print the plan as JSON")
	offline := fs.Bool("offline", false, "do not read the issue from GitHub")
	timeout := fs.Duration("timeout", agents.DefaultCatalogTimeout, "per-provider catalog timeout")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageError{"usage: gh assistant run <owner/repo>#<issue> [--dry-run] [--yes] [--until STAGE]"}
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	if !*dryRun {
		if *offline || *asJSON {
			return usageError{"--offline and --json only apply to --dry-run"}
		}
		a.catalogTimeout = *timeout
		return a.runPipeline(ctx, cfg, pos[0], *yes, *until)
	}
	if *yes || *until != "" {
		return usageError{"--yes and --until do not apply to --dry-run"}
	}
	target, err := plan.ParseTarget(pos[0], cfg.Profiles)
	if err != nil {
		return usageError{err.Error()}
	}
	in := plan.Inputs{Config: cfg, Resolver: &agents.Catalogs{Timeout: *timeout}, Store: state.Store{Dir: a.home}}
	client := a.client
	in.Remotes = client
	id := a.identity(ctx, cfg, !*offline)
	in.Login, in.Author = id.Login, id.author()
	if !*offline {
		in.Issues = client
	}
	if host, err := os.Hostname(); err == nil {
		in.Machine = strings.SplitN(host, ".", 2)[0]
	}
	p, err := plan.Build(ctx, in, target)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(p)
	}
	a.printPlan(p)
	return nil
}

func (a *app) printPlan(p *plan.Plan) {
	w := a.stdout
	j := p.Job
	fmt.Fprintf(w, "DRY RUN: %s  %s#%d", j.ID, j.Upstream, j.Issue)
	if j.Title != "" {
		fmt.Fprintf(w, "  %s", j.Title)
	}
	fmt.Fprintln(w, "\n(no side effects: nothing is written locally or to GitHub; run without --dry-run to execute)")
	fmt.Fprintln(w, "\nAgents (pinned at queue time):")
	for _, rp := range p.Roles {
		pinned := "NONE AVAILABLE"
		if rp.Pinned != nil {
			pinned = rp.Pinned.String() + "  " + rp.Pinned.Command
		}
		fmt.Fprintf(w, "  %-9s %s\n", rp.Role, pinned)
		for _, f := range j.Fallbacks[rp.Role] {
			fmt.Fprintf(w, "            fallback %s\n", f)
		}
		for _, e := range rp.Entries {
			if e.Execution == nil {
				fmt.Fprintf(w, "            unavailable %s: %s\n", e.Ref, e.Error)
			}
		}
	}
	prof := p.Profile
	fmt.Fprintln(w, "\nRepo:")
	fmt.Fprintf(w, "  checkout     %s\n", p.Checkout)
	fmt.Fprintf(w, "  worktree     %s\n", j.Worktree)
	fmt.Fprintf(w, "  branch       %s (from origin/%s)\n", j.Branch, prof.DefaultBranch)
	fork := p.ForkURL
	if fork == "" {
		fork = "(unknown: GitHub login not resolved)"
	}
	fmt.Fprintf(w, "  fork         %s = %s\n", prof.ForkRemote, fork)
	if p.Author != "" {
		fmt.Fprintf(w, "  author       %s\n", p.Author)
	}
	fmt.Fprintf(w, "  update       %s, forcePush=%v\n", prof.Update, prof.ForcePush)
	fmt.Fprintf(w, "  language     %s, commit style %s\n", prof.Language, prof.Commit)
	tmpl := "(none)"
	if j.PRTemplate != "" {
		tmpl = j.PRTemplate
		if p.PRTemplateOK {
			tmpl += " (found)"
		}
	}
	fmt.Fprintf(w, "  PR template  %s\n", tmpl)
	fmt.Fprintf(w, "  claims       %d/%d active for this repo\n", p.ActiveClaims, p.ClaimLimit)
	fmt.Fprintln(w, "\nVerify:")
	for _, v := range j.Verify {
		fmt.Fprintf(w, "  $ %s\n", v)
	}
	fmt.Fprintf(w, "\nClaim (%s):\n", prof.Claim.Mode)
	if j.ClaimText == "" {
		fmt.Fprintln(w, "  (none)")
	}
	for _, line := range strings.Split(j.ClaimText, "\n") {
		if j.ClaimText != "" {
			fmt.Fprintf(w, "  | %s\n", line)
		}
	}
	fmt.Fprintln(w, "\nSteps:")
	for i, s := range p.Steps {
		fmt.Fprintf(w, "  %d. %s\n", i+1, s)
	}
	if len(p.Warnings) > 0 {
		fmt.Fprintln(w, "\nWarnings:")
		for _, wn := range p.Warnings {
			fmt.Fprintf(w, "  ! %s\n", wn)
		}
	}
}
