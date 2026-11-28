package agents

import (
	"context"
	"fmt"
)

// Execution pins the program, model and effort when a job is queued; later
// config edits do not change it.
type Execution struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Command  string `json:"command"`
	Effort   string `json:"effort,omitempty"`
}

func (e Execution) String() string {
	return AgentRef{Provider: e.Provider, Model: e.Model, Effort: e.Effort}.String()
}

// Resolve checks a ref against the live catalog. A missing CLI, unreadable
// catalog or unknown model is an error; nothing is guessed.
func (c *Catalogs) Resolve(ctx context.Context, ref AgentRef) (Execution, error) {
	catalog, err := c.Models(ctx, ref.Provider)
	if err != nil {
		return Execution{}, err
	}
	for _, option := range catalog.Models {
		if option.ID == ref.Model {
			return Execution{Provider: catalog.Provider, Model: option.ID, Command: catalog.Command, Effort: ref.Effort}, nil
		}
	}
	return Execution{}, fmt.Errorf("model %q is not in the current %s catalog", ref.Model, catalog.Provider)
}

// PoolEntry is one pool member after resolution.
type PoolEntry struct {
	Ref       AgentRef   `json:"ref"`
	Execution *Execution `json:"execution,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// ResolvePool resolves every entry in order. Unavailable entries are kept
// with their error so callers can show them; Available returns the usable
// subset in pool order.
func (c *Catalogs) ResolvePool(ctx context.Context, refs []AgentRef) []PoolEntry {
	out := make([]PoolEntry, 0, len(refs))
	for _, ref := range refs {
		entry := PoolEntry{Ref: ref}
		if execution, err := c.Resolve(ctx, ref); err != nil {
			entry.Error = err.Error()
		} else {
			entry.Execution = &execution
		}
		out = append(out, entry)
	}
	return out
}

// Available returns the resolved Executions in pool order.
func Available(entries []PoolEntry) []Execution {
	var out []Execution
	for _, e := range entries {
		if e.Execution != nil {
			out = append(out, *e.Execution)
		}
	}
	return out
}
