// Package config loads and validates ~/.gh-assistant/config.json.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/risk"
)

// Roles are the agent roles, in pipeline order.
var Roles = []string{"triage", "implement", "review", "reply"}

// DefaultWorkdir is where checkouts live: <workdir>/<owner>/<repo>.
const DefaultWorkdir = "~/src"

// Identity overrides who commits and comments are attributed to. Empty
// fields are derived at runtime from `gh api user` and `git config`.
type Identity struct {
	Name   string `json:"name,omitempty"`
	Email  string `json:"email,omitempty"`
	GitHub string `json:"github,omitempty"`
}

// Limits bounds automation.
type Limits struct {
	ActiveClaimsPerRepo int `json:"activeClaimsPerRepo"`
	ReviewRounds        int `json:"reviewRounds"`
	// ScanIssues caps how many open issues one scan reads per repo.
	ScanIssues int `json:"scanIssues,omitempty"`
}

// Config is the on-disk schema.
type Config struct {
	Agents map[string]string `json:"agents"`
	// AllowSameReviewPool silences the warning when review and implement use
	// the identical pool (each review still runs in its own session).
	AllowSameReviewPool bool     `json:"allowSameReviewPool,omitempty"`
	Identity            Identity `json:"identity"`
	Workdir             string   `json:"workdir,omitempty"`
	Limits              Limits   `json:"limits"`
	// Gates sets auto, confirm or off per stage (see GateFor).
	Gates map[string]string `json:"gates,omitempty"`
	Watch Watch             `json:"watch"`
	// Budget bounds the tokens gh-assistant's own agent calls may use.
	Budget Budget `json:"budget"`
	// Risk sets which checkpoints need a person per risk level (see
	// RiskConfirm and internal/risk).
	Risk *Risk `json:"risk,omitempty"`
	// Repos lists bound profile IDs to work on; empty means all profiles.
	Repos    []string                   `json:"repos"`
	Profiles map[string]json.RawMessage `json:"profiles,omitempty"`
}

// Watch tunes `gh assistant watch`.
type Watch struct {
	// ScanSeconds is the interval between scans for new issues.
	ScanSeconds int `json:"scanSeconds"`
	// GraceSeconds is how old an issue must be before it is considered, so
	// a claim or PR link posted right after creation is seen first.
	GraceSeconds int `json:"graceSeconds"`
	// BabysitSeconds is the interval between babysit passes over open jobs.
	BabysitSeconds int `json:"babysitSeconds"`
	// AutoRun starts a job for new eligible candidates (subject to gates and
	// limits); otherwise watch only reports them.
	AutoRun bool `json:"autoRun,omitempty"`
}

// Risk checkpoints: where a job's risk level can require a person.
const (
	// CheckpointStart is before the job first speaks for you or writes code:
	// the claim comment, or the worktree when no claim is posted.
	CheckpointStart = "start"
	// CheckpointSubmit is before the branch is pushed and the PR opened.
	CheckpointSubmit = "submit"
)

// Risk maps risk levels to the checkpoints that need a person. A risk
// checkpoint only ever tightens a gate: an auto gate becomes confirm, a
// confirm or off gate is left as it is.
type Risk struct {
	// Confirm lists, per level (P0, P1, P2), the checkpoints ("start",
	// "submit") that need a person. A level left out keeps its default
	// (DefaultRiskConfirm); an empty list means none.
	Confirm map[string][]string `json:"confirm,omitempty"`
}

// DefaultRiskConfirm: high-risk work is approved before it starts and
// before it is submitted, low-risk work before it is submitted, and work
// that only touches tests and docs follows the gates alone.
var DefaultRiskConfirm = map[string][]string{
	string(risk.High): {CheckpointStart, CheckpointSubmit},
	string(risk.Low):  {CheckpointSubmit},
	string(risk.None): {},
}

// RiskConfirm reports whether a job at level needs a person at checkpoint.
// An empty or unknown level is treated as P0.
func (l *Loaded) RiskConfirm(level risk.Level, checkpoint string) bool {
	if !risk.Valid(level) {
		level = risk.High
	}
	var list []string
	ok := false
	if l.Config.Risk != nil {
		list, ok = l.Config.Risk.Confirm[string(level)]
	}
	if !ok {
		list = DefaultRiskConfirm[string(level)]
	}
	for _, c := range list {
		if c == checkpoint {
			return true
		}
	}
	return false
}

// Budget bounds gh-assistant's own token use. Limits count input, output
// and cache write tokens of the agent calls gh-assistant makes (cache reads
// too with CountCacheReads); 0 means unlimited. Other agent use on the machine
// (your own Claude Code or Codex sessions) is reported by `usage` but never
// counted against these limits.
type Budget struct {
	// PerJobTokens stops a job for a person once its calls used this many.
	PerJobTokens int64 `json:"perJobTokens"`
	// PerDayTokens stops agent work across all jobs for the rest of the
	// local day.
	PerDayTokens int64 `json:"perDayTokens"`
	// PerRepoDayTokens is the same per repository profile.
	PerRepoDayTokens int64 `json:"perRepoDayTokens"`
	// ClaudeMaxTurns is passed to `claude -p --max-turns`; 0 leaves the
	// CLI default.
	ClaudeMaxTurns int `json:"claudeMaxTurns"`
	// CountCacheReads also counts cache reads, which are most of an agent's
	// tokens but cheap, against the limits.
	CountCacheReads bool `json:"countCacheReads,omitempty"`
}

// Count is what usage u counts against the budget.
func (b Budget) Count(u agents.Usage) int64 {
	if b.CountCacheReads {
		return u.Total()
	}
	return u.Total() - u.CacheRead
}

// Default budgets: conservative, so a runaway loop costs little.
const (
	DefaultPerJobTokens     = 2_000_000
	DefaultPerDayTokens     = 10_000_000
	DefaultPerRepoDayTokens = 5_000_000
	DefaultClaudeMaxTurns   = 60
)

// Gate values.
const (
	GateAuto    = "auto"
	GateConfirm = "confirm"
	GateOff     = "off"
)

// DefaultGates: stages that speak for you on GitHub (claim, submit) need
// confirmation until you set them to auto.
var DefaultGates = map[string]string{
	"triage": GateAuto, "claim": GateConfirm, "worktree": GateAuto, "implement": GateAuto,
	"review": GateAuto, "submit": GateConfirm, "babysit": GateAuto, "done": GateAuto,
}

// GateFor returns the gate for a stage.
func (l *Loaded) GateFor(stage string) string {
	if g, ok := l.Config.Gates[stage]; ok {
		return g
	}
	if g, ok := DefaultGates[stage]; ok {
		return g
	}
	return GateAuto
}

// Loaded is a validated config with parsed pools and profiles.
type Loaded struct {
	Path     string
	Exists   bool
	Config   Config
	Pools    map[string][]agents.AgentRef
	Profiles map[string]profiles.Profile
	Warnings []string
}

// Workdir returns the configured workdir or the default.
func (l *Loaded) Workdir() string {
	if l.Config.Workdir != "" {
		return l.Config.Workdir
	}
	return DefaultWorkdir
}

// Home returns the data directory: $GH_ASSISTANT_HOME or ~/.gh-assistant.
func Home() string {
	if h := os.Getenv("GH_ASSISTANT_HOME"); h != "" {
		return profiles.ExpandHome(h)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".gh-assistant"
	}
	return filepath.Join(home, ".gh-assistant")
}

// DefaultPath is <home>/config.json.
func DefaultPath() string { return filepath.Join(Home(), "config.json") }

func defaults() Config {
	return Config{
		Agents: map[string]string{},
		Limits: Limits{ActiveClaimsPerRepo: 2, ReviewRounds: 6, ScanIssues: 100},
		Watch:  Watch{ScanSeconds: 90, GraceSeconds: 60, BabysitSeconds: 3600},
		Budget: Budget{PerJobTokens: DefaultPerJobTokens, PerDayTokens: DefaultPerDayTokens, PerRepoDayTokens: DefaultPerRepoDayTokens,
			ClaudeMaxTurns: DefaultClaudeMaxTurns},
	}
}

// Load reads path (missing file means defaults) and validates it.
func Load(path string) (*Loaded, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		l, verr := Parse(nil)
		if l != nil {
			l.Path = path
			l.Warnings = append([]string{fmt.Sprintf("no config at %s; using defaults (no agent pools, no bound repos)", path)}, l.Warnings...)
		}
		return l, verr
	}
	if err != nil {
		return nil, err
	}
	l, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	l.Path, l.Exists = path, true
	return l, nil
}

func decode(data []byte) (Config, error) {
	cfg := defaults()
	if len(bytes.TrimSpace(data)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return cfg, fmt.Errorf("decode config: %w", err)
		}
		if dec.Decode(new(json.RawMessage)) != io.EOF {
			return cfg, fmt.Errorf("decode config: trailing data")
		}
	}
	if cfg.Agents == nil {
		cfg.Agents = map[string]string{}
	}
	return cfg, nil
}

// Parse decodes and validates config JSON; nil data means defaults.
func Parse(data []byte) (*Loaded, error) {
	cfg, err := decode(data)
	if err != nil {
		return nil, err
	}
	l := &Loaded{Config: cfg, Pools: map[string][]agents.AgentRef{}}
	var errs []string

	known := map[string]bool{}
	for _, r := range Roles {
		known[r] = true
	}
	// Map keys are visited in sorted order so the same file always yields
	// the same error text (watch logs each distinct error once).
	for _, role := range sortedKeys(cfg.Agents) {
		value := cfg.Agents[role]
		if !known[role] {
			errs = append(errs, fmt.Sprintf("agents.%s: unknown role (want %s)", role, strings.Join(Roles, "/")))
			continue
		}
		refs, err := agents.ParsePool(value)
		if err != nil {
			errs = append(errs, fmt.Sprintf("agents.%s: %v", role, err))
			continue
		}
		l.Pools[role] = refs
	}
	for _, role := range Roles {
		if len(l.Pools[role]) == 0 && !hasErrFor(errs, role) {
			l.Warnings = append(l.Warnings, fmt.Sprintf("agents.%s is empty; jobs cannot run that stage", role))
		}
	}
	l.Warnings = append(l.Warnings, reviewWarnings(l.Pools["implement"], l.Pools["review"], cfg.AllowSameReviewPool)...)

	profs, err := profiles.FromConfig(cfg.Profiles)
	if err != nil {
		errs = append(errs, err.Error())
	} else {
		l.Profiles = profs
		ids := make([]string, 0, len(profs))
		for id := range profs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if err := profs[id].Validate(); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if len(cfg.Repos) == 0 {
			l.Config.Repos = ids
		}
		seen := map[string]bool{}
		for _, r := range l.Config.Repos {
			if _, ok := profs[r]; !ok {
				errs = append(errs, fmt.Sprintf("repos: %q has no profile (bind it with `gh assistant bind <owner/repo> --write`)", r))
			}
			if seen[r] {
				errs = append(errs, fmt.Sprintf("repos: %q listed twice", r))
			}
			seen[r] = true
		}
	}

	if cfg.Limits.ActiveClaimsPerRepo < 0 || cfg.Limits.ReviewRounds < 0 || cfg.Limits.ScanIssues < 0 {
		errs = append(errs, "limits must not be negative")
	}
	for _, stage := range sortedKeys(cfg.Gates) {
		g := cfg.Gates[stage]
		if _, ok := DefaultGates[stage]; !ok {
			errs = append(errs, fmt.Sprintf("gates.%s: unknown stage", stage))
		} else if g != GateAuto && g != GateConfirm && g != GateOff {
			errs = append(errs, fmt.Sprintf("gates.%s: %q must be auto, confirm or off", stage, g))
		} else if g == GateOff && (stage == "worktree" || stage == "implement" || stage == "review" || stage == "done") {
			errs = append(errs, fmt.Sprintf("gates.%s: this stage cannot be turned off", stage))
		}
	}
	var riskConfirm map[string][]string
	if cfg.Risk != nil {
		riskConfirm = cfg.Risk.Confirm
	}
	for _, level := range sortedKeys(riskConfirm) {
		if !risk.Valid(risk.Level(level)) {
			errs = append(errs, fmt.Sprintf("risk.confirm.%s: unknown level (use P0, P1 or P2)", level))
			continue
		}
		for _, c := range riskConfirm[level] {
			if c != CheckpointStart && c != CheckpointSubmit {
				errs = append(errs, fmt.Sprintf("risk.confirm.%s: %q must be start or submit", level, c))
			}
		}
	}
	if cfg.Watch.ScanSeconds < 0 || cfg.Watch.GraceSeconds < 0 || cfg.Watch.BabysitSeconds < 0 {
		errs = append(errs, "watch intervals must not be negative")
	}
	if b := cfg.Budget; b.PerJobTokens < 0 || b.PerDayTokens < 0 || b.PerRepoDayTokens < 0 || b.ClaudeMaxTurns < 0 {
		errs = append(errs, "budget values must not be negative (0 means unlimited)")
	}
	if cfg.Limits.ScanIssues > 1000 {
		errs = append(errs, "limits.scanIssues must be at most 1000")
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid config:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return l, nil
}

// AddProfile stores a profile in the config file at path (creating it if
// missing), adds its ID to repos, validates the result and writes it
// atomically. Other settings are preserved.
func AddProfile(path string, p profiles.Profile) error {
	_, err := Update(path, AnyVersion, func(cfg *Config) error { return AddProfileTo(cfg, p) })
	return err
}

// AddProfileTo stores p in cfg and lists it in repos.
func AddProfileTo(cfg *Config, p profiles.Profile) error {
	if _, ok := cfg.Profiles[p.ID]; ok {
		return fmt.Errorf("profile %q already exists", p.ID)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]json.RawMessage{}
	}
	cfg.Profiles[p.ID] = raw
	if cfg.Repos == nil {
		cfg.Repos = []string{}
	}
	// An empty repos list already means "every profile".
	listed := len(cfg.Repos) == 0
	for _, r := range cfg.Repos {
		listed = listed || r == p.ID
	}
	if !listed {
		cfg.Repos = append(cfg.Repos, p.ID)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func hasErrFor(errs []string, role string) bool {
	for _, e := range errs {
		if strings.HasPrefix(e, "agents."+role+":") {
			return true
		}
	}
	return false
}

// reviewWarnings flags pools that would let an agent review its own work.
func reviewWarnings(implement, review []agents.AgentRef, allowSame bool) []string {
	if len(implement) == 0 || len(review) == 0 {
		return nil
	}
	if agents.FormatPool(implement) == agents.FormatPool(review) {
		if allowSame {
			return nil
		}
		return []string{"agents.review is identical to agents.implement; reviews would come from the same agents that wrote the code (set allowSameReviewPool to accept this)"}
	}
	if implement[0].Provider == review[0].Provider && implement[0].Model == review[0].Model && !allowSame {
		return []string{fmt.Sprintf("agents.review and agents.implement both start with %s:%s; review will need a separate session", review[0].Provider, review[0].Model)}
	}
	return nil
}
