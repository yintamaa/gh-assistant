package pipeline

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/state"
	"github.com/yintamaa/gh-assistant/internal/usage"
)

// budgetPrefix starts the reason of a job stopped by a token budget.
const budgetPrefix = "token budget exceeded"

// checkBudget returns a block error when job, having spent extra more
// tokens in a call not recorded yet, is over a configured budget. Day
// budgets count only gh-assistant's own agent calls (the job files), for the
// local day of now.
func (e *Engine) checkBudget(job *state.Job, extra agents.Usage) error {
	b := e.Cfg.Config.Budget
	if b.PerJobTokens <= 0 && b.PerDayTokens <= 0 && b.PerRepoDayTokens <= 0 {
		return nil
	}
	mine := job.Usage()
	mine.Add(extra)
	if n := b.Count(mine); b.PerJobTokens > 0 && n >= b.PerJobTokens {
		return block("%s (this job used %s of %s tokens per job; raise budget.perJobTokens or set it to 0, then resume)",
			budgetPrefix, usage.Short(n), usage.Short(b.PerJobTokens))
	}
	if b.PerDayTokens <= 0 && b.PerRepoDayTokens <= 0 {
		return nil
	}
	day, unreadable := e.ownDay(job, extra)
	if unreadable > 0 {
		return block("%s check failed: %d job files could not be read, so today's usage is unknown; fix or remove them, then resume",
			budgetPrefix, unreadable)
	}
	// A spent day budget pauses the job (waiting) rather than stopping it
	// for a person: watch resumes it once the budget resets at local
	// midnight, like any other waiting job.
	if b.PerDayTokens > 0 && day.Total >= b.PerDayTokens {
		return wait("%s (gh-assistant used %s of %s tokens today; agent work resumes after local midnight, or raise budget.perDayTokens and resume)",
			budgetPrefix, usage.Short(day.Total), usage.Short(b.PerDayTokens))
	}
	if r := day.Repos[job.Repo]; b.PerRepoDayTokens > 0 && r >= b.PerRepoDayTokens {
		return wait("%s (%s used %s of %s tokens today; agent work resumes after local midnight, or raise budget.perRepoDayTokens and resume)",
			budgetPrefix, job.Repo, usage.Short(r), usage.Short(b.PerRepoDayTokens))
	}
	return nil
}

// ownDay is today's own usage from the job files, with job's unsaved
// attempts (and extra) in place of its saved copy.
func (e *Engine) ownDay(job *state.Job, extra agents.Usage) (usage.Day, int) {
	jobs, errs := e.Store.List()
	now := e.localNow()
	list := make([]state.Job, 0, len(jobs)+1)
	for _, j := range jobs {
		if j.ID != job.ID {
			list = append(list, j)
		}
	}
	cur := *job
	if !extra.IsZero() {
		cur.Attempts = append(append([]state.Attempt(nil), job.Attempts...), state.Attempt{At: now, Usage: &extra})
	}
	list = append(list, cur)
	return usage.OwnDay(list, now, e.Cfg.Config.Budget), len(errs)
}

// isBudget reports whether err stops or pauses a job for a token budget.
func isBudget(err error) bool {
	var b blockError
	var w waitError
	return (errors.As(err, &b) && strings.HasPrefix(b.reason, budgetPrefix)) || (errors.As(err, &w) && strings.HasPrefix(w.reason, budgetPrefix))
}

func (e *Engine) localNow() time.Time {
	if e.Now != nil {
		return e.Now().Local()
	}
	return time.Now()
}

// DayBudgetLeft reports whether gh-assistant may start agent work for repo
// today; when it may not, reason says which budget is spent.
func (e *Engine) DayBudgetLeft(repo string) (bool, string) {
	b := e.Cfg.Config.Budget
	if b.PerDayTokens <= 0 && b.PerRepoDayTokens <= 0 {
		return true, ""
	}
	jobs, errs := e.Store.List()
	if len(errs) > 0 {
		// Usage in a file that cannot be read is unknown, not zero.
		return false, fmt.Sprintf("%s check failed: %d job files could not be read", budgetPrefix, len(errs))
	}
	day := usage.OwnDay(jobs, e.localNow(), b)
	if b.PerDayTokens > 0 && day.Total >= b.PerDayTokens {
		return false, fmt.Sprintf("%s for today (%s of %s)", budgetPrefix, usage.Short(day.Total), usage.Short(b.PerDayTokens))
	}
	if r := day.Repos[repo]; repo != "" && b.PerRepoDayTokens > 0 && r >= b.PerRepoDayTokens {
		return false, fmt.Sprintf("%s for %s today (%s of %s)", budgetPrefix, repo, usage.Short(r), usage.Short(b.PerRepoDayTokens))
	}
	return true, ""
}
