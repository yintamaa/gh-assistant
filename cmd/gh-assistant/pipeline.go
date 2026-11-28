package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/pipeline"
	"github.com/yintamaa/gh-assistant/internal/plan"
	"github.com/yintamaa/gh-assistant/internal/state"
)

func hostname() string {
	if host, err := os.Hostname(); err == nil {
		return strings.SplitN(host, ".", 2)[0]
	}
	return ""
}

// confirm answers a confirm gate: --yes approves; otherwise ask on a
// terminal; without a terminal the gate stays closed.
func (a *app) confirm(yes bool) func(job *state.Job, stage, summary string) bool {
	return func(job *state.Job, stage, summary string) bool {
		if yes {
			fmt.Fprintf(a.stdout, "%s: %s approved by --yes\n", job.ID, stage)
			return true
		}
		if !a.interactive {
			return false
		}
		fmt.Fprintf(a.stdout, "\n%s: the %s stage will %s\n\nProceed? [y/N] ", job.ID, stage, summary)
		answer := make(chan string, 1)
		go func() {
			line, _ := bufio.NewReader(a.stdin).ReadString('\n')
			answer <- line
		}()
		select {
		case line := <-answer:
			return strings.EqualFold(strings.TrimSpace(line), "y") || strings.EqualFold(strings.TrimSpace(line), "yes")
		case <-a.ctx.Done():
			// Ctrl-C: treat as "no"; the job waits at this gate.
			fmt.Fprintln(a.stdout)
			return false
		}
	}
}

func (a *app) engine(ctx context.Context, cfg *config.Loaded, yes bool, until string) (*pipeline.Engine, error) {
	id := a.identity(ctx, cfg, true)
	// gh writes as whoever it is logged in as; read-back matches that
	// account, so it must be the identity the user configured.
	viewer, err := a.client.Viewer(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the GitHub account gh is logged in as: %w", err)
	}
	if id.Login != "" && !strings.EqualFold(id.Login, viewer.Login) {
		return nil, fmt.Errorf("gh is logged in as %s but identity.github is %s; switch accounts with `gh auth switch` or fix the config", viewer.Login, id.Login)
	}
	id.Login = viewer.Login
	return &pipeline.Engine{
		Cfg: cfg, Store: state.Store{Dir: a.home}, Runner: runner, Agents: &agents.Runner{},
		Identity: pipeline.Identity{Login: id.Login, Name: id.Name, Email: id.Email},
		Machine:  hostname(), Confirm: a.confirm(yes), Until: until, Out: a.stdout,
		AllowWrites: true, ReadbackDelay: a.readbackDelay,
	}, nil
}

// requiredRoles must be pinned before a job is created; without them the
// job could claim an issue it cannot implement or review.
var requiredRoles = []string{"triage", "implement", "review"}

// newJob creates a job with agents pinned now (later config edits only affect
// new jobs). It runs under the job's lock and never overwrites an existing
// job: a concurrent `run` or `watch` that created it first wins.
func (a *app) newJob(ctx context.Context, cfg *config.Loaded, t plan.Target) (*state.Job, error) {
	store := state.Store{Dir: a.home}
	id := state.JobID(t.Repo, t.Issue)
	unlock, err := store.Lock(id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if existing, err := store.Load(id); err == nil {
		return &existing, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ident := a.identity(ctx, cfg, true)
	in := plan.Inputs{Config: cfg, Resolver: &agents.Catalogs{Timeout: a.catalogTimeout}, Store: store, Issues: a.client,
		Login: ident.Login, Author: ident.author(), Machine: hostname()}
	p, err := plan.Build(ctx, in, t)
	if err != nil {
		return nil, err
	}
	job := p.Job
	var missing []string
	for _, role := range requiredRoles {
		if _, ok := job.Executions[role]; !ok {
			missing = append(missing, role)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("no available agent for %s; check `gh assistant agents` and the agents config (nothing was saved)", strings.Join(missing, ", "))
	}
	job.Note(time.Now().UTC(), "triage", "queued with %d pinned roles", len(job.Executions))
	if err := store.Save(&job, time.Now().UTC()); err != nil {
		return nil, err
	}
	return &job, nil
}

// loadOrCreate resumes an existing job or creates one.
func (a *app) loadOrCreate(ctx context.Context, cfg *config.Loaded, t plan.Target) (*state.Job, error) {
	store := state.Store{Dir: a.home}
	job, err := store.Load(state.JobID(t.Repo, t.Issue))
	if err == nil {
		return &job, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return a.newJob(ctx, cfg, t)
}

func validStage(s string) bool {
	for _, st := range state.Stages {
		if st == s {
			return true
		}
	}
	return false
}

func (a *app) runPipeline(ctx context.Context, cfg *config.Loaded, target string, yes bool, until string) error {
	if until != "" && !validStage(until) {
		return usageError{fmt.Sprintf("--until %q: want one of %s", until, strings.Join(state.Stages, ", "))}
	}
	t, err := plan.ParseTarget(target, cfg.Profiles)
	if err != nil {
		return usageError{err.Error() + " (bind the repository first: gh assistant bind <owner/repo> --write)"}
	}
	job, err := a.loadOrCreate(ctx, cfg, t)
	if err != nil {
		return err
	}
	if job.Terminal() {
		fmt.Fprintf(a.stdout, "%s is %s (%s); nothing to do\n", job.ID, job.Status, firstNonEmpty(job.Reason, job.Outcome))
		return nil
	}
	eng, err := a.engine(ctx, cfg, yes, until)
	if err != nil {
		return err
	}
	if err := eng.Run(ctx, job); err != nil {
		return err
	}
	a.printJobLine(job)
	return nil
}

func (a *app) printJobLine(job *state.Job) {
	line := fmt.Sprintf("%s: stage %s, status %s", job.ID, job.Stage, job.Status)
	if job.Reason != "" {
		line += ": " + job.Reason
	}
	if job.PRURL != "" {
		line += " (" + job.PRURL + ")"
	}
	fmt.Fprintln(a.stdout, line)
}

func (a *app) babysit(ctx context.Context, args []string) error {
	fs := a.newFlags("babysit")
	yes := fs.Bool("yes", false, "approve confirm gates")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	store := state.Store{Dir: a.home}
	var jobs []state.Job
	if len(pos) == 1 {
		t, err := plan.ParseTarget(pos[0], cfg.Profiles)
		if err != nil {
			return usageError{err.Error()}
		}
		job, err := store.Load(state.JobID(t.Repo, t.Issue))
		if err != nil {
			return err
		}
		jobs = []state.Job{job}
	} else if len(pos) == 0 {
		all, errs := store.List()
		for _, e := range errs {
			fmt.Fprintln(a.stderr, "warning:", e)
		}
		for _, j := range all {
			// Blocked jobs wait for a person; resume one by naming it.
			if !j.Terminal() && j.Status != state.StatusBlocked {
				jobs = append(jobs, j)
			}
		}
	} else {
		return usageError{"usage: gh assistant babysit [<repo>#<issue>] [--yes]"}
	}
	if len(jobs) == 0 {
		fmt.Fprintln(a.stdout, "no open PRs to babysit")
		return nil
	}
	// No --until: a babysit pass returns by itself, and a merged or closed
	// PR continues into done (cleanup) in the same run.
	eng, err := a.engine(ctx, cfg, *yes, "")
	if err != nil {
		return err
	}
	var errs []error
	for i := range jobs {
		job := &jobs[i]
		if job.Stage != "babysit" && job.Stage != "done" {
			// Not at babysit yet: only keep a live claim from going stale.
			if job.HoldsClaim() {
				if err := eng.Maintain(ctx, job); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", job.ID, err))
				}
			}
			fmt.Fprintf(a.stdout, "%s is at stage %s; use `gh assistant run` to continue it\n", job.ID, job.Stage)
			continue
		}
		if err := eng.Run(ctx, job); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", job.ID, err))
		}
		a.printJobLine(job)
	}
	return errors.Join(errs...)
}

func (a *app) abandon(ctx context.Context, args []string) error {
	fs := a.newFlags("abandon")
	reason := fs.String("reason", "", "why the work is given up (posted after \"Abandon:\")")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(*reason) == "" {
		return usageError{"usage: gh assistant abandon <repo>#<issue> --reason TEXT [--yes]"}
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	t, err := plan.ParseTarget(pos[0], cfg.Profiles)
	if err != nil {
		return usageError{err.Error()}
	}
	store := state.Store{Dir: a.home}
	job, err := store.Load(state.JobID(t.Repo, t.Issue))
	if err != nil {
		return err
	}
	if job.Terminal() {
		fmt.Fprintf(a.stdout, "%s is already %s\n", job.ID, job.Status)
		return nil
	}
	if !a.confirm(*yes)(&job, "abandon", "post \"Abandon: "+*reason+"\" (if a claim is live) and stop the job") {
		return fmt.Errorf("not confirmed; re-run with --yes")
	}
	eng, err := a.engine(ctx, cfg, *yes, "")
	if err != nil {
		return err
	}
	if err := eng.Abandon(ctx, &job, *reason); err != nil {
		return err
	}
	a.printJobLine(&job)
	return nil
}

func (a *app) watch(ctx context.Context, args []string) error {
	fs := a.newFlags("watch")
	once := fs.Bool("once", false, "run one scan and one babysit pass, then exit")
	yes := fs.Bool("yes", false, "approve confirm gates for jobs watch runs")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usageError{"watch takes no arguments; it covers the repositories listed in `repos`"}
	}
	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	eng, err := a.engine(ctx, cfg, *yes, "")
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "watching %s (scan every %ds, babysit every %ds; Ctrl-C to stop)\n",
		strings.Join(cfg.Config.Repos, ", "), cfg.Config.Watch.ScanSeconds, cfg.Config.Watch.BabysitSeconds)
	path := a.configFile()
	return eng.Watch(ctx, pipeline.WatchOptions{
		Once: *once,
		// eng.Cfg is the config of the current pass (watch reloads it).
		NewJob: func(ctx context.Context, repo string, issue int) (*state.Job, error) {
			return a.newJob(ctx, eng.Cfg, plan.Target{Repo: repo, Issue: issue})
		},
		Reload: func() (*config.Loaded, error) { return reloadConfig(path, eng.Cfg.Exists) },
	})
}

// reloadConfig re-reads the config for a running watch. existed tells
// whether the config in use was read from a file. A file that is gone, or
// that is empty (an editor may be halfway through saving it), is an error
// rather than a silent switch to the defaults, which bind no repositories.
// The file is read once, so it cannot change between the checks and parsing.
func reloadConfig(path string, existed bool) (*config.Loaded, error) {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && existed:
		return nil, fmt.Errorf("%s no longer exists", path)
	case errors.Is(err, fs.ErrNotExist):
		return config.Load(path)
	case err != nil:
		return nil, err
	case len(bytes.TrimSpace(data)) == 0:
		return nil, fmt.Errorf("%s is empty", path)
	}
	l, err := config.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	l.Path, l.Exists = path, true
	return l, nil
}
