package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// CalendarDays is how many days the daily grid covers (12 weeks).
const CalendarDays = 84

// Day is gh-assistant's own usage on one local day.
type Day struct {
	Total int64
	Repos map[string]int64
}

func localDay(t time.Time, loc *time.Location) string { return t.In(loc).Format("2006-01-02") }

// OwnDay adds up what the agent calls recorded in jobs on now's local day
// count against b, in total and per repository profile.
func OwnDay(jobs []state.Job, now time.Time, b config.Budget) Day {
	d := Day{Repos: map[string]int64{}}
	today := localDay(now, now.Location())
	for i := range jobs {
		for _, a := range jobs[i].Attempts {
			if a.Usage == nil || localDay(a.At, now.Location()) != today {
				continue
			}
			n := b.Count(*a.Usage)
			d.Total += n
			d.Repos[jobs[i].Repo] += n
		}
	}
	return d
}

// Short formats a token count: 950, 12.3K, 4.5M, 1.2B.
func Short(n int64) string {
	f := float64(n)
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 1_000_000:
		return trimZero(fmt.Sprintf("%.1f", f/1e3)) + "K"
	case n < 1_000_000_000:
		return trimZero(fmt.Sprintf("%.1f", f/1e6)) + "M"
	}
	return trimZero(fmt.Sprintf("%.1f", f/1e9)) + "B"
}

func trimZero(s string) string { return strings.TrimSuffix(s, ".0") }

// DayTotal is one day of the calendar.
type DayTotal struct {
	Day   string       `json:"day"`
	Usage agents.Usage `json:"usage"`
	Total int64        `json:"total"`
	// Own is the part gh-assistant's own calls used.
	Own int64 `json:"own"`
}

// Group is one line of a breakdown.
type Group struct {
	Key      string       `json:"key"`
	Name     string       `json:"name"`
	Provider string       `json:"provider,omitempty"`
	Usage    agents.Usage `json:"usage"`
	Total    int64        `json:"total"`
}

// JobGroup is one gh-assistant job's usage.
type JobGroup struct {
	ID       string `json:"id"`
	Repo     string `json:"repo"`
	Upstream string `json:"upstream"`
	Issue    int    `json:"issue"`
	Title    string `json:"title,omitempty"`
	Status   string `json:"status,omitempty"`
	Stage    string `json:"stage"`
	// Own is the tokens of the job's agent calls in the window, as the CLIs
	// reported them; Logged is other sessions found in its worktree.
	Own    agents.Usage `json:"own"`
	Logged agents.Usage `json:"logged"`
	Total  int64        `json:"total"`
	// AllTime is what the job's own calls count against the per-job budget
	// over its whole life.
	AllTime int64 `json:"allTime"`
	Calls   int   `json:"calls"`
}

// RepoBudget is one repository's own usage today.
type RepoBudget struct {
	Repo  string `json:"repo"`
	Used  int64  `json:"used"`
	Limit int64  `json:"limit"`
	State string `json:"state"`
}

// BudgetView is gh-assistant's budget status today.
type BudgetView struct {
	PerJob     int64 `json:"perJobTokens"`
	PerDay     int64 `json:"perDayTokens"`
	PerRepoDay int64 `json:"perRepoDayTokens"`
	MaxTurns   int   `json:"claudeMaxTurns"`
	// CountsCacheReads says whether Today, Repos and job budgets include
	// cache reads.
	CountsCacheReads bool         `json:"countCacheReads"`
	Today            int64        `json:"today"`
	State            string       `json:"state"` // ok, near (80% or more), over, unknown (job files unreadable)
	Repos            []RepoBudget `json:"repos"`
}

// Source is one log directory.
type Source struct {
	Provider string `json:"provider"`
	Dir      string `json:"dir"`
	Found    bool   `json:"found"`
}

// Window totals.
type Totals struct {
	Today agents.Usage `json:"today"`
	Week  agents.Usage `json:"week"`
	Month agents.Usage `json:"month"`
}

// Report scopes: every agent on the machine, or gh-assistant's own calls.
const (
	ScopeAll = "all"
	ScopeOwn = "own"
)

// ValidScope says whether s names a report scope.
func ValidScope(s string) bool { return s == ScopeAll || s == ScopeOwn }

// Report is the usage summary shown by `usage` and the console.
type Report struct {
	// Scope is set to ScopeOwn when every figure counts gh-assistant's own
	// calls only; it is left out for the machine-wide report.
	Scope       string    `json:"scope,omitempty"`
	GeneratedAt time.Time `json:"generatedAt"`
	IndexedAt   time.Time `json:"indexedAt"`
	Today       string    `json:"today"`
	Days        int       `json:"days"`
	// Totals are machine-wide: every session log plus gh-assistant's own
	// calls that leave no log.
	Totals Totals `json:"totals"`
	// Own are gh-assistant's own calls only.
	Own Totals `json:"own"`
	// Calendar is the last CalendarDays days; Daily is the last Days days.
	Calendar  []DayTotal `json:"calendar"`
	Daily     []DayTotal `json:"daily"`
	Providers []Group    `json:"providers"`
	Models    []Group    `json:"models"`
	Projects  []Group    `json:"projects"`
	Jobs      []JobGroup `json:"jobs"`
	Budget    BudgetView `json:"budget"`
	Sources   []Source   `json:"sources"`
	Stats     Stats      `json:"stats"`
}

// ProviderName is the display name of a provider.
func ProviderName(p string) string {
	switch p {
	case Claude:
		return "Claude Code"
	case Codex:
		return "Codex"
	}
	return p
}

// splitAgent splits "codex:model@effort".
func splitAgent(s string) (provider, model string) {
	provider, model, _ = strings.Cut(s, ":")
	if i := strings.LastIndex(model, "@"); i > 0 {
		model = model[:i]
	}
	if model == "" {
		model = "unknown"
	}
	return provider, model
}

// ownRow is one recorded agent call as a row.
type ownRow struct {
	Row
	sessions []string
	job      int
}

// BuildInput is what a report is built from.
type BuildInput struct {
	Index  *Index
	Stats  Stats
	Jobs   []state.Job
	Budget config.Budget
	Days   int
	Now    time.Time
	Loc    *time.Location
	// Sources are the log directories, for display.
	Sources []Source
	// Unreadable counts job files that could not be read.
	Unreadable int
	// Scope ScopeOwn builds every section from the job files' records of
	// gh-assistant's own calls alone; the session logs are left out.
	Scope string
}

func status(used, limit int64) string {
	switch {
	case limit <= 0:
		return "ok"
	case used >= limit:
		return "over"
	case used*5 >= limit*4:
		return "near"
	}
	return "ok"
}

// Build summarises the index and the job files.
func Build(in BuildInput) Report {
	loc := in.Loc
	if loc == nil {
		loc = time.Local
	}
	if in.Days <= 0 {
		in.Days = 30
	}
	now := in.Now.In(loc)
	today := now.Format("2006-01-02")
	dayAgo := func(n int) string { return now.AddDate(0, 0, -n).Format("2006-01-02") }
	weekFrom, monthFrom, windowFrom, calFrom := dayAgo(6), dayAgo(29), dayAgo(in.Days-1), dayAgo(CalendarDays-1)
	if windowFrom < calFrom {
		calFrom = windowFrom
	}

	rep := Report{GeneratedAt: in.Now.UTC(), Today: today, Days: in.Days, Sources: in.Sources, Stats: in.Stats,
		Providers: []Group{}, Models: []Group{}, Projects: []Group{}, Jobs: []JobGroup{}}
	if in.Scope == ScopeOwn {
		// Without the index every machine-wide figure below is made of the
		// own rows alone, each counted in full: totals, days, agents,
		// models, projects (the job's repository) and jobs.
		rep.Scope = ScopeOwn
		in.Index = nil
	}
	if in.Index != nil {
		rep.IndexedAt = in.Index.UpdatedAt
	}

	// gh-assistant's own calls.
	var own []ownRow
	ownSessions := map[string]bool{}
	for ji := range in.Jobs {
		j := &in.Jobs[ji]
		project := j.Upstream
		if project == "" {
			project = j.Repo
		}
		for _, a := range j.Attempts {
			if a.Usage == nil {
				continue
			}
			provider, model := splitAgent(a.Agent)
			r := ownRow{Row: Row{Day: localDay(a.At, loc), Provider: provider, Model: model, Project: project, Job: j.ID, Usage: *a.Usage}, job: ji}
			if a.Session != "" {
				r.sessions = strings.Split(a.Session, ",")
				for _, s := range r.sessions {
					ownSessions[s] = true
				}
			}
			if len(a.ByModel) > 0 && len(r.sessions) == 0 {
				// One row per model the call used, so By model is right.
				for m, u := range a.ByModel {
					mr := r
					mr.Model, mr.Usage = m, u
					own = append(own, mr)
				}
				continue
			}
			own = append(own, r)
		}
	}

	cal := map[string]*DayTotal{}
	providers, models, projects := map[string]*Group{}, map[string]*Group{}, map[string]*Group{}
	jobs := map[string]*JobGroup{}
	jobIdx := map[string]int{}
	for i := range in.Jobs {
		jobIdx[in.Jobs[i].ID] = i
	}
	jobFor := func(id string) *JobGroup {
		if g, ok := jobs[id]; ok {
			return g
		}
		g := &JobGroup{ID: id}
		if i, ok := jobIdx[id]; ok {
			j := &in.Jobs[i]
			g.Repo, g.Upstream, g.Issue, g.Title, g.Status, g.Stage = j.Repo, j.Upstream, j.Issue, j.Title, j.Status, j.Stage
			g.AllTime = in.Budget.Count(j.Usage())
		}
		jobs[id] = g
		return g
	}
	bump := func(m map[string]*Group, key, name, provider string, u agents.Usage) {
		g, ok := m[key]
		if !ok {
			g = &Group{Key: key, Name: name, Provider: provider}
			m[key] = g
		}
		g.Usage.Add(u)
	}
	// machine counts one row towards the machine-wide figures.
	machine := func(r Row) {
		if r.Day >= calFrom && r.Day <= today {
			d := cal[r.Day]
			if d == nil {
				d = &DayTotal{Day: r.Day}
				cal[r.Day] = d
			}
			d.Usage.Add(r.Usage)
		}
		if r.Day == today {
			rep.Totals.Today.Add(r.Usage)
		}
		if r.Day >= weekFrom && r.Day <= today {
			rep.Totals.Week.Add(r.Usage)
		}
		if r.Day >= monthFrom && r.Day <= today {
			rep.Totals.Month.Add(r.Usage)
		}
		if r.Day < windowFrom || r.Day > today {
			return
		}
		bump(providers, r.Provider, ProviderName(r.Provider), r.Provider, r.Usage)
		bump(models, r.Provider+"\x00"+r.Model, r.Model, r.Provider, r.Usage)
		bump(projects, r.Project, r.Project, "", r.Usage)
	}
	if in.Index != nil {
		for _, r := range in.Index.Rows {
			machine(r)
			if r.Job != "" && r.Day >= windowFrom && r.Day <= today && !ownSessions[r.Session] {
				jobFor(r.Job).Logged.Add(r.Usage)
			}
		}
	}
	// What the index has counted per session.
	indexed := map[string]agents.Usage{}
	if in.Index != nil {
		for _, r := range in.Index.Rows {
			if r.Session != "" {
				u := indexed[r.Session]
				u.Add(r.Usage)
				indexed[r.Session] = u
			}
		}
	}
	for _, r := range own {
		// A call that left session logs is counted by the index as far as
		// the index has read them; the job file adds only what the index
		// has not seen yet (a refresh during the review, a deleted log).
		mr := r.Row
		if len(r.sessions) > 0 {
			var seen agents.Usage
			for _, s := range r.sessions {
				seen.Add(indexed[s])
			}
			mr.Usage = minus(r.Usage, seen)
		}
		if !mr.Usage.IsZero() {
			machine(mr)
		}
		if r.Day >= calFrom && r.Day <= today {
			d := cal[r.Day]
			if d == nil {
				d = &DayTotal{Day: r.Day}
				cal[r.Day] = d
			}
			d.Own += r.Usage.Total()
		}
		if r.Day == today {
			rep.Own.Today.Add(r.Usage)
		}
		if r.Day >= weekFrom && r.Day <= today {
			rep.Own.Week.Add(r.Usage)
		}
		if r.Day >= monthFrom && r.Day <= today {
			rep.Own.Month.Add(r.Usage)
		}
		if r.Day >= windowFrom && r.Day <= today {
			g := jobFor(r.Job)
			g.Own.Add(r.Usage)
			g.Calls++
		}
	}

	days := func(n int) []DayTotal {
		out := make([]DayTotal, 0, n)
		for i := n - 1; i >= 0; i-- {
			day := dayAgo(i)
			d := DayTotal{Day: day}
			if c := cal[day]; c != nil {
				d = *c
			}
			d.Total = d.Usage.Total()
			out = append(out, d)
		}
		return out
	}
	rep.Calendar, rep.Daily = days(CalendarDays), days(in.Days)
	rep.Providers = sorted(providers)
	rep.Models = sorted(models)
	rep.Projects = sorted(projects)
	for _, g := range jobs {
		g.Total = g.Own.Total() + g.Logged.Total()
		if g.Total > 0 {
			rep.Jobs = append(rep.Jobs, *g)
		}
	}
	sort.Slice(rep.Jobs, func(a, b int) bool {
		if rep.Jobs[a].Total != rep.Jobs[b].Total {
			return rep.Jobs[a].Total > rep.Jobs[b].Total
		}
		return rep.Jobs[a].ID < rep.Jobs[b].ID
	})

	b := in.Budget
	day := OwnDay(in.Jobs, now, b)
	if in.Unreadable > 0 {
		rep.Stats.Errors = append(rep.Stats.Errors, fmt.Sprintf("%d job files could not be read; gh-assistant's usage today is unknown and day budgets pause agent work", in.Unreadable))
	}
	rep.Budget = BudgetView{PerJob: b.PerJobTokens, PerDay: b.PerDayTokens, PerRepoDay: b.PerRepoDayTokens, MaxTurns: b.ClaudeMaxTurns, CountsCacheReads: b.CountCacheReads,
		Today: day.Total, State: status(day.Total, b.PerDayTokens), Repos: []RepoBudget{}}
	for repo, used := range day.Repos {
		rb := RepoBudget{Repo: repo, Used: used, Limit: b.PerRepoDayTokens, State: status(used, b.PerRepoDayTokens)}
		rep.Budget.Repos = append(rep.Budget.Repos, rb)
		if rank(rb.State) > rank(rep.Budget.State) {
			rep.Budget.State = rb.State
		}
	}
	sort.Slice(rep.Budget.Repos, func(a, b int) bool { return rep.Budget.Repos[a].Used > rep.Budget.Repos[b].Used })
	if in.Unreadable > 0 && (b.PerDayTokens > 0 || b.PerRepoDayTokens > 0) {
		rep.Budget.State = "unknown"
	}
	return rep
}

// minus is a - b per kind, never below zero.
func minus(a, b agents.Usage) agents.Usage {
	d := func(x, y int64) int64 {
		if x > y {
			return x - y
		}
		return 0
	}
	return agents.Usage{Input: d(a.Input, b.Input), CacheWrite: d(a.CacheWrite, b.CacheWrite), CacheRead: d(a.CacheRead, b.CacheRead),
		Output: d(a.Output, b.Output), Reasoning: d(a.Reasoning, b.Reasoning)}
}

func rank(s string) int {
	switch s {
	case "over":
		return 2
	case "near":
		return 1
	}
	return 0
}

func sorted(m map[string]*Group) []Group {
	out := make([]Group, 0, len(m))
	for _, g := range m {
		g.Total = g.Usage.Total()
		if g.Total > 0 {
			out = append(out, *g)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Total != out[b].Total {
			return out[a].Total > out[b].Total
		}
		return out[a].Key < out[b].Key
	})
	return out
}

// Collect refreshes the index (at most every minAge) and builds a report
// for the last days days. Scope ScopeOwn reads only the job files and
// leaves the session logs and the index alone.
func Collect(home string, cfg *config.Loaded, days int, scope string, minAge time.Duration, now time.Time) (Report, error) {
	jobs, jobErrs := state.Store{Dir: home}.List()
	opt := Options{Home: home, Jobs: jobs, MinAge: minAge, Now: func() time.Time { return now }}
	opt.fill()
	var (
		ix    *Index
		stats Stats
		err   error
	)
	if scope != ScopeOwn {
		ix, stats, err = Refresh(opt)
	}
	var budget config.Budget
	if cfg != nil {
		budget = cfg.Config.Budget
	}
	sources := []Source{
		{Provider: Claude, Dir: filepath.Join(opt.ClaudeDir, "projects"), Found: exists(filepath.Join(opt.ClaudeDir, "projects"))},
		{Provider: Codex, Dir: filepath.Join(opt.CodexDir, "sessions"), Found: exists(filepath.Join(opt.CodexDir, "sessions"))},
	}
	rep := Build(BuildInput{Index: ix, Stats: stats, Jobs: jobs, Budget: budget, Days: days, Now: now, Sources: sources, Unreadable: len(jobErrs), Scope: scope})
	return rep, err
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
