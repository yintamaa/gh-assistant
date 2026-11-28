package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/plan"
)

func (a *app) agents(ctx context.Context, args []string) error {
	fs := a.newFlags("agents")
	asJSON := fs.Bool("json", false, "print JSON")
	timeout := fs.Duration("timeout", agents.DefaultCatalogTimeout, "per-provider catalog timeout")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	catalogs := &agents.Catalogs{Timeout: *timeout}
	cfg, cfgErr := a.loadConfig()
	report := plan.Agents(ctx, catalogs, cfg, cfgErr)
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
