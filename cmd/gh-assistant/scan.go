package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/scan"
	"github.com/yintamaa/gh-assistant/internal/state"
)

type repoScan struct {
	Repo       string           `json:"repo"`
	Upstream   string           `json:"upstream"`
	Error      string           `json:"error,omitempty"`
	Candidates []scan.Candidate `json:"candidates"`
}

func (a *app) scan(ctx context.Context, args []string) error {
	fs := a.newFlags("scan")
	repo := fs.String("repo", "", "only this repo profile")
	asJSON := fs.Bool("json", false, "print JSON")
	markSeen := fs.Bool("mark-seen", false, "record the scanned issue versions in $GH_ASSISTANT_HOME/seen/<repo>.json")
	limit := fs.Int("limit", 0, "max open issues per repo (default limits.scanIssues)")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	repos := cfg.Config.Repos
	if *repo != "" {
		if _, ok := cfg.Profiles[*repo]; !ok {
			return usageError{fmt.Sprintf("no profile %q", *repo)}
		}
		repos = []string{*repo}
	}
	n := *limit
	if n <= 0 {
		n = cfg.Config.Limits.ScanIssues
	}
	store := state.Store{Dir: a.home}
	client := a.client
	opt := scan.Options{Now: time.Now().UTC(), Self: a.identity(ctx, cfg, true).Login}
	var results []repoScan
	failed := 0
	for _, id := range repos {
		prof := cfg.Profiles[id]
		rs := repoScan{Repo: id, Upstream: prof.Upstream}
		seen, err := store.LoadSeen(id)
		if err != nil {
			fmt.Fprintln(a.stderr, "warning:", err)
		}
		issues, err := client.OpenIssues(ctx, prof.Upstream, n)
		if err != nil {
			rs.Error = err.Error()
			failed++
		} else {
			rs.Candidates = scan.Run(id, prof, issues, seen, opt)
			if *markSeen {
				scan.MarkSeen(&seen, rs.Candidates)
				if err := store.SaveSeen(seen); err != nil {
					return err
				}
			}
		}
		results = append(results, rs)
	}
	if *asJSON {
		if err := a.printJSON(results); err != nil {
			return err
		}
	} else {
		a.printScan(results, *markSeen)
	}
	if failed == len(repos) {
		return fmt.Errorf("scan failed for every repo")
	}
	return nil
}

func (a *app) printScan(results []repoScan, marked bool) {
	w := a.stdout
	for i, rs := range results {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "== %s (%s)\n", rs.Repo, rs.Upstream)
		if rs.Error != "" {
			fmt.Fprintf(w, "  ERROR %s\n", rs.Error)
			continue
		}
		var eligible, excluded []scan.Candidate
		for _, c := range rs.Candidates {
			if c.Eligible() {
				eligible = append(eligible, c)
			} else {
				excluded = append(excluded, c)
			}
		}
		fmt.Fprintf(w, "  %d open issues: %d candidates, %d excluded\n", len(rs.Candidates), len(eligible), len(excluded))
		if len(eligible) > 0 {
			fmt.Fprintln(w, "\n  Candidates:")
			for _, c := range eligible {
				mark := []byte("  ")
				if !c.Seen {
					mark[0] = '*'
				}
				if c.Old {
					mark[1] = '~'
				}
				fmt.Fprintf(w, "  %s %3d  #%-6d %s\n", mark, c.Score, c.Number, truncate(c.Title, 90))
				if len(c.Reasons) > 0 {
					fmt.Fprintf(w, "              %s\n", strings.Join(c.Reasons, "; "))
				}
				for _, n := range c.Notes {
					fmt.Fprintf(w, "              note: %s\n", n)
				}
			}
		}
		if len(excluded) > 0 {
			fmt.Fprintln(w, "\n  Excluded:")
			sort.SliceStable(excluded, func(x, y int) bool { return excluded[x].Number > excluded[y].Number })
			for _, c := range excluded {
				fmt.Fprintf(w, "    #%-6d %s\n              %s\n", c.Number, truncate(c.Title, 90), strings.Join(c.Excluded, "; "))
			}
		}
	}
	fmt.Fprintln(w, "\n* = not seen before at this version")
	fmt.Fprintln(w, "~ = created more than scan.maxAgeHours ago; watch does not report it as new")
	if marked {
		fmt.Fprintln(w, "seen state updated")
	}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
