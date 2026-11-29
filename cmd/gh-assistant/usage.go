package main

import (
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/usage"
)

// usageNow is the clock of `usage`; tests replace it.
var usageNow = time.Now

func (a *app) usage(args []string) error {
	fs := a.newFlags("usage")
	days := fs.Int("days", 7, "days to cover (1-90)")
	by := fs.String("by", "day", "group by day, model, project, provider or job")
	scope := fs.String("scope", usage.ScopeAll, "all agents on this machine (all) or gh-assistant's own calls only (own)")
	asJSON := fs.Bool("json", false, "print the full report as JSON")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usageError{"usage takes no arguments"}
	}
	if *days < 1 || *days > 90 {
		return usageError{"--days must be between 1 and 90"}
	}
	switch *by {
	case "day", "model", "project", "provider", "job":
	default:
		return usageError{"--by must be day, model, project, provider or job"}
	}
	if !usage.ValidScope(*scope) {
		return usageError{"--scope must be all or own"}
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	rep, err := usage.Collect(a.home, cfg, *days, *scope, 0, usageNow())
	if err != nil {
		return err
	}
	for _, e := range rep.Stats.Errors {
		fmt.Fprintln(a.stderr, "warning:", e)
	}
	if *asJSON {
		return a.printJSON(rep)
	}
	a.printUsage(rep, *by)
	return nil
}

func (a *app) printUsage(rep usage.Report, by string) {
	t := rep.Totals
	if rep.Scope == usage.ScopeOwn {
		fmt.Fprintf(a.stdout, "gh-assistant only: today %s · 7 days %s · 30 days %s tokens\n",
			usage.Short(t.Today.Total()), usage.Short(t.Week.Total()), usage.Short(t.Month.Total()))
	} else {
		fmt.Fprintf(a.stdout, "All agents on this machine: today %s · 7 days %s · 30 days %s tokens\n",
			usage.Short(t.Today.Total()), usage.Short(t.Week.Total()), usage.Short(t.Month.Total()))
	}
	b := rep.Budget
	limit := "unlimited"
	if b.PerDay > 0 {
		limit = usage.Short(b.PerDay)
	}
	fmt.Fprintf(a.stdout, "gh-assistant's own calls: today %s of %s per day (%s) · 7 days %s\n",
		usage.Short(b.Today), limit, b.State, usage.Short(rep.Own.Week.Total()))
	for _, s := range rep.Sources {
		if !s.Found && rep.Scope != usage.ScopeOwn {
			fmt.Fprintf(a.stdout, "no %s logs at %s\n", usage.ProviderName(s.Provider), s.Dir)
		}
	}
	fmt.Fprintln(a.stdout)

	tw := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	head := map[string]string{"day": "DAY", "model": "MODEL", "project": "PROJECT", "provider": "AGENT", "job": "JOB"}[by]
	fmt.Fprintf(tw, "%s\t%7s %11s %10s %7s %7s\n", head, "INPUT", "CACHE WRITE", "CACHE READ", "OUTPUT", "TOTAL")
	line := func(name string, u agents.Usage) {
		fmt.Fprintf(tw, "%s\t%7s %11s %10s %7s %7s\n", name, usage.Short(u.Input), usage.Short(u.CacheWrite), usage.Short(u.CacheRead), usage.Short(u.Output), usage.Short(u.Total()))
	}
	var sum agents.Usage
	rows := 0
	switch by {
	case "day":
		cal := rep.Daily
		for i := len(cal) - 1; i >= 0; i-- {
			line(cal[i].Day, cal[i].Usage)
			sum.Add(cal[i].Usage)
			rows++
		}
	case "job":
		for _, j := range rep.Jobs {
			u := j.Own
			u.Add(j.Logged)
			line(j.ID, u)
			sum.Add(u)
			rows++
		}
	default:
		groups := map[string][]usage.Group{"model": rep.Models, "project": rep.Projects, "provider": rep.Providers}[by]
		for _, g := range groups {
			name := g.Name
			if by == "model" {
				name = g.Name + " (" + usage.ProviderName(g.Provider) + ")"
			}
			line(name, g.Usage)
			sum.Add(g.Usage)
			rows++
		}
	}
	if rows == 0 {
		tw.Flush()
		if rep.Scope == usage.ScopeOwn {
			fmt.Fprintf(a.stdout, "no gh-assistant agent calls recorded in the last %d days\n", rep.Days)
		} else {
			fmt.Fprintf(a.stdout, "no usage in the last %d days\n", rep.Days)
		}
		return
	}
	line("total", sum)
	tw.Flush()
	if by == "job" && rep.Scope != usage.ScopeOwn {
		fmt.Fprintln(a.stdout, "\njob rows add the job's own calls and other sessions found in its worktree")
	}
}
