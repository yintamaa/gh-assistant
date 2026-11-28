// Package agents parses per-role agent pools, detects installed agent CLIs,
// reads their real model catalogs and pins pool entries to Executions.
package agents

import (
	"fmt"
	"strings"
)

// MaxPoolAgents bounds one role's pool so a config cannot grow into an
// arbitrary execution list.
const MaxPoolAgents = 8

// Providers lists the supported CLIs in display order.
var Providers = []string{"codex", "claude"}

// AgentRef is one pool entry: a supported CLI plus a model from its catalog.
type AgentRef struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Effort is the reasoning effort; empty keeps the CLI default.
	Effort string `json:"effort,omitempty"`
}

func (r AgentRef) String() string {
	s := r.Provider + ":" + r.Model
	if r.Effort != "" {
		s += "@" + r.Effort
	}
	return s
}

// CanonicalProvider maps accepted aliases to codex or claude.
func CanonicalProvider(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "codex":
		return "codex", nil
	case "claude", "claude-code":
		return "claude", nil
	default:
		return "", fmt.Errorf("unsupported agent CLI %q (want codex or claude)", value)
	}
}

// effortLevels is the union of all CLIs' levels; it is only used to decide
// whether an "@suffix" is an effort or part of a model ID.
var effortLevels = map[string]bool{"minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// NormalizeEffort validates an effort for a provider: codex uses
// model_reasoning_effort (minimal..xhigh); Claude Code uses --effort (low..max).
func NormalizeEffort(provider, value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "", nil
	}
	allowed := []string{"minimal", "low", "medium", "high", "xhigh"}
	if provider == "claude" {
		allowed = []string{"low", "medium", "high", "xhigh", "max"}
	}
	for _, level := range allowed {
		if value == level {
			return value, nil
		}
	}
	return "", fmt.Errorf("%s effort must be one of %s", provider, strings.Join(allowed, "/"))
}

// splitEffort splits "model@effort" only when the suffix is a known level, so
// model IDs that legitimately contain "@" survive.
func splitEffort(model string) (string, string) {
	i := strings.LastIndex(model, "@")
	if i <= 0 {
		return model, ""
	}
	if level := strings.ToLower(model[i+1:]); effortLevels[level] {
		return model[:i], level
	}
	return model, ""
}

// ValidModelID rejects IDs that could be read as CLI options or break the
// pool syntax. The same check guards catalog entries.
func ValidModelID(id string) bool {
	return id != "" && len(id) <= 200 && !strings.HasPrefix(id, "-") && !strings.ContainsAny(id, ", \t\r\n\x00")
}

// ParsePool parses "provider:model[@effort],…". Order is kept, duplicates
// (same provider and model) are dropped, and anything that could inject CLI
// options is rejected.
func ParsePool(value string) ([]AgentRef, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	parts := strings.Split(value, ",")
	if len(parts) > MaxPoolAgents {
		return nil, fmt.Errorf("agent pool allows at most %d entries", MaxPoolAgents)
	}
	seen := map[string]bool{}
	out := make([]AgentRef, 0, len(parts))
	for _, part := range parts {
		provider, model, ok := strings.Cut(strings.TrimSpace(part), ":")
		provider, model = strings.TrimSpace(provider), strings.TrimSpace(model)
		model, effort := splitEffort(model)
		if !ok || provider == "" || !ValidModelID(model) {
			return nil, fmt.Errorf("invalid agent pool entry %q (want provider:model[@effort])", part)
		}
		canonical, err := CanonicalProvider(provider)
		if err != nil {
			return nil, err
		}
		if effort, err = NormalizeEffort(canonical, effort); err != nil {
			return nil, fmt.Errorf("agent %s:%s: %w", canonical, model, err)
		}
		key := canonical + ":" + model
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, AgentRef{Provider: canonical, Model: model, Effort: effort})
	}
	return out, nil
}

// FormatPool renders a canonical pool string for comparison and display.
func FormatPool(refs []AgentRef) string {
	parts := make([]string, len(refs))
	for i, ref := range refs {
		parts[i] = ref.String()
	}
	return strings.Join(parts, ",")
}
