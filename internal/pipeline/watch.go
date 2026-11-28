package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/scan"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// WatchOptions tune Watch.
type WatchOptions struct {
	// Once runs one scan and one babysit pass, then returns.
	Once bool
	// NewJob creates (and pins agents for) a job; used when watch.autoRun
	// is set.
	NewJob func(ctx context.Context, repo string, issue int) (*state.Job, error)
	// Reload re-reads and validates the config. Watch calls it before every
	// pass; on an error it keeps the last good config. Nil keeps the
	// config watch started with.
	Reload func() (*config.Loaded, error)

	// afterJob runs between autoRun jobs so long jobs do not delay claim
	// renewals and babysitting of open PRs.
	afterJob func()
	// failures counts errors in the current pass.
	failures int
	// status is the heartbeat file other processes (the console) read.
	status *watchStatus
	// warned holds the reload problems already logged since the last good
	// load, so each one is logged once.
	warned map[string]bool
	// budgetNoted holds the spent-budget notices already logged, so each
	// is logged once a day.
	budgetNoted map[string]bool
	// budgetSpent caches, within one pass, the repositories whose day
	// budget is spent; it is cleared at every pass and after every run.
	budgetSpent map[string]bool
}

// budgetLeft reports whether agent work may start for repo, logging a
// spent day budget once per day and reason.
func (o *WatchOptions) budgetLeft(e *Engine, repo string) bool {
	if o.budgetSpent[repo] {
		return false
	}
	ok, reason := e.DayBudgetLeft(repo)
	if ok {
		return true
	}
	if o.budgetSpent == nil {
		o.budgetSpent = map[string]bool{}
	}
	o.budgetSpent[repo] = true
	key := e.localNow().Format("2006-01-02") + " " + reason
	if o.budgetNoted == nil {
		o.budgetNoted = map[string]bool{}
	}
	if !o.budgetNoted[key] {
		o.budgetNoted[key] = true
		e.printf("watch: %s; no agent work until local midnight (scans and claim renewals go on)", reason)
	}
	return false
}

// reload swaps in a freshly loaded config. A problem keeps the current
// config and is logged once until a load succeeds again.
func (o *WatchOptions) reload(e *Engine) {
	if o.Reload == nil {
		return
	}
	l, err := o.Reload()
	if err != nil {
		// Counted every time, so `watch --once` exits non-zero; logged once.
		o.failures++
		msg := fmt.Sprintf("watch: config reload failed, keeping the last good config: %v", err)
		if o.warned == nil {
			o.warned = map[string]bool{}
		}
		if !o.warned[msg] {
			o.warned[msg] = true
			e.printf("%s", msg)
			if o.status != nil {
				o.status.update(func(st *state.WatchStatus) {
					st.Errors = appendWatchError(st.Errors, state.WatchError{At: e.now(), Message: msg})
				})
			}
		}
		return
	}
	o.warned = nil
	if !reflect.DeepEqual(l.Config, e.Cfg.Config) {
		e.printf("watch: config changed; using it from this pass on")
		for _, w := range l.Warnings {
			e.printf("watch: warning: %s", w)
		}
	}
	e.Cfg = l
}

func appendWatchError(errs []state.WatchError, we state.WatchError) []state.WatchError {
	errs = append(errs, we)
	if len(errs) > maxWatchErrors {
		errs = errs[len(errs)-maxWatchErrors:]
	}
	return errs
}

// intervals returns the scan and babysit intervals of the current config.
func (e *Engine) intervals() (scan, babysit time.Duration) {
	w := e.Cfg.Config.Watch
	scan = time.Duration(w.ScanSeconds) * time.Second
	if scan <= 0 {
		scan = 90 * time.Second
	}
	babysit = time.Duration(w.BabysitSeconds) * time.Second
	if babysit <= 0 {
		babysit = time.Hour
	}
	return scan, babysit
}

func (o *WatchOptions) fail(e *Engine, format string, args ...any) {
	o.failures++
	e.printf(format, args...)
	if o.status != nil {
		msg := fmt.Sprintf(format, args...)
		o.status.update(func(st *state.WatchStatus) {
			st.Errors = appendWatchError(st.Errors, state.WatchError{At: e.now(), Message: msg})
		})
	}
}

// Bounds for the watch status file.
const (
	maxWatchErrors     = 20
	maxWatchCandidates = 30 // per repository
)

// watchStatus keeps <home>/watch.json current: a heartbeat while watch
// runs, its last passes and what the last scan found. Write failures are
// ignored: the file is informational.
type watchStatus struct {
	mu       sync.Mutex
	store    state.Store
	st       state.WatchStatus
	disabled bool
}

func (w *watchStatus) update(fn func(*state.WatchStatus)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.disabled {
		return
	}
	if fn != nil {
		fn(&w.st)
	}
	w.st.HeartbeatAt = time.Now().UTC()
	_ = w.store.SaveWatch(w.st)
}

// Watch scans bound repositories for new issues and babysits open jobs until
// ctx is cancelled. The config is reloaded before every pass (see
// WatchOptions.Reload), so gates, pools, profiles, repos and intervals
// changed meanwhile apply from the next pass on.
func (e *Engine) Watch(ctx context.Context, opt WatchOptions) error {
	scanEvery, babysitEvery := e.intervals()
	// Only one watch per data directory writes watch.json; another one
	// (a `watch --once` next to a running watch) leaves it alone.
	status := &watchStatus{store: e.Store, st: state.WatchStatus{PID: os.Getpid(), StartedAt: time.Now().UTC()}}
	describe := func(st *state.WatchStatus) {
		st.Repos, st.AutoRun = e.Cfg.Config.Repos, e.Cfg.Config.Watch.AutoRun
		st.ScanSeconds, st.BabysitSeconds = int(scanEvery/time.Second), int(babysitEvery/time.Second)
		// Candidates of repositories no longer watched would never be
		// replaced by a scan.
		watched := map[string]bool{}
		for _, r := range st.Repos {
			watched[r] = true
		}
		kept := st.Candidates[:0]
		for _, c := range st.Candidates {
			if watched[c.Repo] {
				kept = append(kept, c)
			}
		}
		st.Candidates = kept
	}
	describe(&status.st)
	if err := os.MkdirAll(e.Store.Dir, 0o700); err != nil {
		return err
	}
	if unlock, err := state.LockPath(filepath.Join(e.Store.Dir, ".watch.lock")); err == nil {
		defer unlock()
	} else {
		e.printf("watch: another watch is running for %s; this one does not update watch.json", e.Store.Dir)
		status.disabled = true
	}
	opt.status = status
	status.update(nil)
	beat := make(chan struct{})
	go func() {
		t := time.NewTicker(state.WatchHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-beat:
				return
			case <-t.C:
				status.update(nil)
			}
		}
	}()
	defer func() {
		close(beat)
		status.update(func(st *state.WatchStatus) { st.StoppedAt = time.Now().UTC() })
	}()
	// reload picks up config edits made since the last pass. It runs
	// before every scan and every babysit pass, including the babysit passes
	// between autoRun jobs.
	reload := func() {
		opt.reload(e)
		scanEvery, babysitEvery = e.intervals()
		status.update(describe)
	}
	var lastScan, lastBabysit time.Time
	babysitIfDue := func() {
		if lastBabysit.IsZero() || time.Since(lastBabysit) >= babysitEvery {
			reload()
			now := time.Now()
			lastBabysit = now
			e.babysitOnce(ctx, &opt)
			status.update(func(st *state.WatchStatus) { st.LastBabysit = now.UTC() })
		}
	}
	opt.afterJob = babysitIfDue
	for {
		opt.failures = 0
		if lastScan.IsZero() || time.Since(lastScan) >= scanEvery {
			reload()
			now := time.Now()
			lastScan = now
			e.scanOnce(ctx, &opt)
			status.update(func(st *state.WatchStatus) { st.LastScan = now.UTC() })
		}
		babysitIfDue()
		if opt.Once {
			if opt.failures > 0 {
				return fmt.Errorf("watch: %d operation(s) failed in this pass (see above)", opt.failures)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(5 * time.Second):
		}
	}
}

func (e *Engine) scanOnce(ctx context.Context, opt *WatchOptions) {
	opt.budgetSpent = nil
	// The listing uses the config of this pass throughout; a babysit pass
	// between autoRun jobs may reload e.Cfg, and jobs run with the new one.
	cfg := e.Cfg
	reader := ghx.NewClient(e.Runner)
	jobs, _ := e.Store.List()
	have := map[string]bool{}
	for _, j := range jobs {
		have[j.ID] = true
	}
	limit := cfg.Config.Limits.ScanIssues
	if limit <= 0 {
		limit = 100
	}
	grace := time.Duration(cfg.Config.Watch.GraceSeconds) * time.Second
	for _, repo := range cfg.Config.Repos {
		prof := cfg.Profiles[repo]
		issues, err := reader.OpenIssues(ctx, prof.Upstream, limit)
		if err != nil {
			opt.fail(e, "watch: scan %s: %v", repo, err)
			continue
		}
		seen, err := e.Store.LoadSeen(repo)
		if err != nil {
			opt.fail(e, "watch: %s: %v; skipping this repository", repo, err)
			continue
		}
		cands := scan.Run(repo, prof, issues, seen, scan.Options{Now: e.now(), Self: e.Identity.Login, Grace: grace, NewOnly: true})
		var reported []scan.Candidate
		record := make([]state.WatchCandidate, 0, len(cands))
		for _, c := range cands {
			wc := state.WatchCandidate{Repo: repo, Number: c.Number, Title: c.Title, URL: c.URL, Score: c.Score, Excluded: c.Excluded, Seen: c.Seen}
			if have[state.JobID(repo, c.Number)] {
				wc.Job = state.JobID(repo, c.Number)
			}
			record = append(record, wc)
		}
		setAction := func(number int, action, job string) {
			for i := range record {
				if record[i].Number == number {
					record[i].Action = action
					if job != "" {
						record[i].Job = job
					}
				}
			}
		}
		// A babysit pass between autoRun jobs may reload the config. still
		// reports whether it still watches this repository at the upstream
		// that was scanned; if not, the rest of these candidates wait for a
		// scan with the new config.
		still := func() bool {
			cur, ok := e.Cfg.Profiles[repo]
			return ok && slices.Contains(e.Cfg.Config.Repos, repo) && strings.EqualFold(cur.Upstream, prof.Upstream)
		}
		for _, c := range cands {
			if !still() {
				break
			}
			if !c.Eligible() || c.Seen || have[state.JobID(repo, c.Number)] {
				continue
			}
			e.printf("watch: new candidate %s#%d (score %d): %s", prof.Upstream, c.Number, c.Score, c.Title)
			// autoRun is read from the current config.
			if e.Cfg.Config.Watch.AutoRun && opt.NewJob != nil && !opt.budgetLeft(e, repo) {
				// Not marked seen: a scan after the budget resets starts it.
				setAction(c.Number, "deferred", "")
				continue
			}
			if e.Cfg.Config.Watch.AutoRun && opt.NewJob != nil {
				job, err := opt.NewJob(ctx, repo, c.Number)
				if err != nil {
					// Not marked seen: the next scan retries it.
					opt.fail(e, "watch: create job for #%d: %v", c.Number, err)
					setAction(c.Number, "failed", "")
					continue
				}
				setAction(c.Number, "started", job.ID)
				reported = append(reported, c)
				err = e.Run(ctx, job)
				opt.budgetSpent = nil // the run may have used tokens
				if err != nil {
					opt.fail(e, "watch: %s: %v", job.ID, err)
				}
				if opt.afterJob != nil {
					opt.afterJob()
				}
				continue
			}
			setAction(c.Number, "reported", "")
			reported = append(reported, c)
		}
		if opt.status != nil && still() {
			if len(record) > maxWatchCandidates {
				record = record[:maxWatchCandidates]
			}
			opt.status.update(func(st *state.WatchStatus) {
				kept := st.Candidates[:0]
				for _, old := range st.Candidates {
					if old.Repo != repo {
						kept = append(kept, old)
					}
				}
				st.Candidates = append(kept, record...)
			})
		}
		if len(reported) > 0 {
			scan.MarkSeen(&seen, reported)
			if err := e.Store.SaveSeen(seen); err != nil {
				opt.fail(e, "watch: save seen state: %v", err)
			}
		}
	}
}

// babysitOnce runs a babysit pass on open PRs and renews live claims.
func (e *Engine) babysitOnce(ctx context.Context, opt *WatchOptions) {
	opt.budgetSpent = nil
	jobs, errs := e.Store.List()
	for _, err := range errs {
		opt.fail(e, "watch: %v", err)
	}
	selected := map[string]bool{}
	for _, r := range e.Cfg.Config.Repos {
		selected[r] = true
	}
	for i := range jobs {
		job := &jobs[i]
		// Only repositories listed in `repos` are acted on.
		if job.Terminal() || !selected[job.Repo] {
			continue
		}
		if job.Status == state.StatusBlocked {
			// A blocked job is not re-run, but its live claim is still
			// renewed until a person releases it.
			if job.HoldsClaim() {
				if err := e.Maintain(ctx, job); err != nil {
					opt.fail(e, "watch: %s: %v", job.ID, err)
				}
			}
			continue
		}
		// With the day budget spent, jobs before the babysit stage are left
		// for tomorrow (their next step is an agent call). Babysit still
		// runs: reading the PR, marking merged or closed jobs done, cleaning
		// up and merging the base branch need no agent, and an agent call it
		// does need makes the job wait at the budget check.
		if job.Stage != "babysit" && job.Stage != "done" && !opt.budgetLeft(e, job.Repo) {
			// No agent work today; a live claim is still renewed.
			if job.HoldsClaim() {
				if err := e.Maintain(ctx, job); err != nil {
					opt.fail(e, "watch: %s: %v", job.ID, err)
				}
			}
			continue
		}
		// The list may be stale by now: a run re-checks under the job's lock
		// that the job was not stopped for a person meanwhile.
		sched := *e
		sched.scheduled = true
		var err error
		switch {
		case job.Stage == "babysit" || job.Stage == "done":
			err = sched.Run(ctx, job)
		case e.Cfg.Config.Watch.AutoRun:
			// Resume jobs that stopped on a transient error, a claim limit or
			// a gate; confirm gates and blocked jobs still need a person.
			err = sched.Run(ctx, job)
		case job.HoldsClaim():
			err = e.Maintain(ctx, job)
		}
		opt.budgetSpent = nil // the run may have used tokens
		if err != nil {
			opt.fail(e, "watch: %s: %v", job.ID, err)
		}
	}
}

// Maintain renews a job's claim if it is due, without running any stage.
func (e *Engine) Maintain(ctx context.Context, job *state.Job) error {
	unlock, err := e.lockFresh(job)
	if err != nil {
		return err
	}
	defer unlock()
	jc, err := e.jobContext(job)
	if err != nil {
		return err
	}
	if err := e.maintainClaim(ctx, jc); err != nil {
		return e.settle(job, job.Stage, err)
	}
	return nil
}
