package plan

import (
	"context"
	"sync"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
)

// ProviderReport is one agent CLI: where it is, its version and its live
// model catalog.
type ProviderReport struct {
	agents.Installed
	Models       []agents.ModelOption `json:"models,omitempty"`
	CatalogError string               `json:"catalogError,omitempty"`
}

// AgentsReport is what `gh assistant agents` shows: the detected CLIs, their
// catalogs and every role pool resolved against them.
type AgentsReport struct {
	Providers []ProviderReport `json:"providers"`
	Roles     []RolePlan       `json:"roles"`
	Config    string           `json:"config"`
	Error     string           `json:"configError,omitempty"`
	Warnings  []string         `json:"warnings,omitempty"`
}

// DetectProviders detects every supported CLI and reads its model catalog,
// in parallel. A failing CLI is reported, not fatal.
func DetectProviders(ctx context.Context, catalogs *agents.Catalogs) []ProviderReport {
	out := make([]ProviderReport, len(agents.Providers))
	var wg sync.WaitGroup
	for i, p := range agents.Providers {
		wg.Add(1)
		go func(i int, p string) {
			defer wg.Done()
			r := ProviderReport{Installed: catalogs.Detector.Detect(ctx, p)}
			if r.Command != "" {
				catalog, err := catalogs.Models(ctx, p)
				if err != nil {
					r.CatalogError = err.Error()
				}
				r.Models = catalog.Models
			}
			out[i] = r
		}(i, p)
	}
	wg.Wait()
	return out
}

// ResolveRoles resolves each role's pool in cfg against the catalogs.
func ResolveRoles(ctx context.Context, catalogs *agents.Catalogs, cfg *config.Loaded) []RolePlan {
	var out []RolePlan
	for _, role := range config.Roles {
		refs := cfg.Pools[role]
		rp := RolePlan{Role: role, Pool: agents.FormatPool(refs), Entries: catalogs.ResolvePool(ctx, refs)}
		if avail := agents.Available(rp.Entries); len(avail) > 0 {
			rp.Pinned = &avail[0]
		}
		out = append(out, rp)
	}
	return out
}

// Agents builds the report for cfg (or the error loading it).
func Agents(ctx context.Context, catalogs *agents.Catalogs, cfg *config.Loaded, cfgErr error) AgentsReport {
	report := AgentsReport{Providers: DetectProviders(ctx, catalogs)}
	if cfgErr != nil {
		report.Error = cfgErr.Error()
		return report
	}
	report.Config = cfg.Path
	report.Warnings = cfg.Warnings
	report.Roles = ResolveRoles(ctx, catalogs, cfg)
	return report
}
