package pipeline

import (
	"context"
	"fmt"
	"time"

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

	// afterJob runs between autoRun jobs so long jobs do not delay claim
	// renewals and babysitting of open PRs.
	afterJob func()
	// failures counts errors in the current pass.
	failures int
}

func (o *WatchOptions) fail(e *Engine, format string, args ...any) {
	o.failures++
	e.printf(format, args...)
}

// Watch scans bound repositories for new issues and babysits open jobs until
// ctx is cancelled.
func (e *Engine) Watch(ctx context.Context, opt WatchOptions) error {
	w := e.Cfg.Config.Watch
	scanEvery := time.Duration(w.ScanSeconds) * time.Second
	if scanEvery <= 0 {
		scanEvery = 90 * time.Second
	}
	babysitEvery := time.Duration(w.BabysitSeconds) * time.Second
	if babysitEvery <= 0 {
		babysitEvery = time.Hour
	}
	var lastScan, lastBabysit time.Time
	babysitIfDue := func() {
		if now := time.Now(); lastBabysit.IsZero() || now.Sub(lastBabysit) >= babysitEvery {
			lastBabysit = now
			e.babysitOnce(ctx, &opt)
		}
	}
	opt.afterJob = babysitIfDue
	for {
		opt.failures = 0
		if now := time.Now(); lastScan.IsZero() || now.Sub(lastScan) >= scanEvery {
			lastScan = now
			e.scanOnce(ctx, &opt)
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
	reader := ghx.NewClient(e.Runner)
	jobs, _ := e.Store.List()
	have := map[string]bool{}
	for _, j := range jobs {
		have[j.ID] = true
	}
	limit := e.Cfg.Config.Limits.ScanIssues
	if limit <= 0 {
		limit = 100
	}
	grace := time.Duration(e.Cfg.Config.Watch.GraceSeconds) * time.Second
	for _, repo := range e.Cfg.Config.Repos {
		prof := e.Cfg.Profiles[repo]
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
		cands := scan.Run(repo, prof, issues, seen, scan.Options{Now: e.now(), Self: e.Identity.Login, Grace: grace})
		var reported []scan.Candidate
		for _, c := range cands {
			if !c.Eligible() || c.Seen || have[state.JobID(repo, c.Number)] {
				continue
			}
			e.printf("watch: new candidate %s#%d (score %d): %s", prof.Upstream, c.Number, c.Score, c.Title)
			if e.Cfg.Config.Watch.AutoRun && opt.NewJob != nil {
				job, err := opt.NewJob(ctx, repo, c.Number)
				if err != nil {
					// Not marked seen: the next scan retries it.
					opt.fail(e, "watch: create job for #%d: %v", c.Number, err)
					continue
				}
				reported = append(reported, c)
				if err := e.Run(ctx, job); err != nil {
					opt.fail(e, "watch: %s: %v", job.ID, err)
				}
				if opt.afterJob != nil {
					opt.afterJob()
				}
				continue
			}
			reported = append(reported, c)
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
		var err error
		switch {
		case job.Stage == "babysit" || job.Stage == "done":
			err = e.Run(ctx, job)
		case e.Cfg.Config.Watch.AutoRun:
			// Resume jobs that stopped on a transient error, a claim limit or
			// a gate; confirm gates and blocked jobs still need a person.
			err = e.Run(ctx, job)
		case job.HoldsClaim():
			err = e.Maintain(ctx, job)
		}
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
