package main

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/plan"
)

type providerReport struct {
	agents.Installed
	Models       []agents.ModelOption `json:"models,omitempty"`
	CatalogError string               `json:"catalogError,omitempty"`
}

type agentsReport struct {
	Providers []providerReport `json:"providers"`
	Roles     []plan.RolePlan  `json:"roles"`
	Config    string           `json:"config"`
	Error     string           `json:"configError,omitempty"`
}

func (a *app) agents(ctx context.Context, args []string) error {
	fs := a.newFlags("agents")
	asJSON := fs.Bool("json", false, "print JSON")
	timeout := fs.Duration("timeout", agents.DefaultCatalogTimeout, "per-provider catalog timeout")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	catalogs := &agents.Catalogs{Timeout: *timeout}
	report := agentsReport{Providers: make([]providerReport, len(agents.Providers))}
	var wg sync.WaitGroup
	for i, p := range agents.Providers {
		wg.Add(1)
		go func(i int, p string) {
			defer wg.Done()
			r := providerReport{Installed: catalogs.Detector.Detect(ctx, p)}
			if r.Command != "" {
				catalog, err := catalogs.Models(ctx, p)
				if err != nil {
					r.CatalogError = err.Error()
				}
				r.Models = catalog.Models
			}
			report.Providers[i] = r
		}(i, p)
	}
	wg.Wait()

	cfg, cfgErr := a.loadConfig()
	if cfgErr != nil {
		report.Error = cfgErr.Error()
	} else {
		report.Config = cfg.Path
		for _, role := range config.Roles {
			refs := cfg.Pools[role]
			rp := plan.RolePlan{Role: role, Pool: agents.FormatPool(refs), Entries: catalogs.ResolvePool(ctx, refs)}
			if avail := agents.Available(rp.Entries); len(avail) > 0 {
				rp.Pinned = &avail[0]
			}
			report.Roles = append(report.Roles, rp)
		}
	}
	if *asJSON {
		if err := a.printJSON(report); err != nil {
			return err
		}
		return cfgErr
	}

	w := a.stdout
	fmt.Fprintln(w, "CLIs:")
	for _, p := range report.Providers {
		if p.Command == "" {
			fmt.Fprintf(w, "  %-7s not found (%s)\n", p.Provider, p.Error)
		} else {
			fmt.Fprintf(w, "  %-7s %s  %s\n", p.Provider, p.Command, p.Version)
		}
	}
	fmt.Fprintln(w, "\nModel catalogs:")
	for _, p := range report.Providers {
		switch {
		case p.Command == "":
			fmt.Fprintf(w, "  %s: (CLI not installed)\n", p.Provider)
		case p.CatalogError != "":
			fmt.Fprintf(w, "  %s: ERROR %s\n", p.Provider, p.CatalogError)
		default:
			ids := make([]string, 0, len(p.Models))
			for _, m := range p.Models {
				id := m.ID
				if m.Default {
					id += "*"
				}
				ids = append(ids, id)
			}
			fmt.Fprintf(w, "  %s (%d): %s\n", p.Provider, len(ids), strings.Join(ids, ", "))
		}
	}
	if cfgErr != nil {
		return cfgErr
	}
	fmt.Fprintf(w, "\nRole pools (%s):\n", report.Config)
	for _, rp := range report.Roles {
		if rp.Pool == "" {
			fmt.Fprintf(w, "  %-9s (empty)\n", rp.Role)
			continue
		}
		pinned := "NONE AVAILABLE"
		if rp.Pinned != nil {
			pinned = rp.Pinned.String()
		}
		fmt.Fprintf(w, "  %-9s -> %s\n", rp.Role, pinned)
		for _, e := range rp.Entries {
			if e.Execution != nil {
				fmt.Fprintf(w, "            ok  %s  (%s)\n", e.Ref, e.Execution.Command)
			} else {
				fmt.Fprintf(w, "            --  %s  unavailable: %s\n", e.Ref, e.Error)
			}
		}
	}
	return nil
}
