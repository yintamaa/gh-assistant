package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/state"
)

func TestWatchWritesItsStatus(t *testing.T) {
	e := newEnv(t, `, "watch": {"graceSeconds": 0}`)
	if err := e.eng.Watch(context.Background(), WatchOptions{Once: true}); err != nil {
		t.Fatal(err)
	}
	st, ok, err := e.eng.Store.LoadWatch()
	if err != nil || !ok {
		t.Fatalf("watch status: ok=%v err=%v", ok, err)
	}
	if st.LastScan.IsZero() || st.StoppedAt.IsZero() || st.Running(time.Now()) {
		t.Fatalf("status %+v", st)
	}
	if len(st.Candidates) != 1 || st.Candidates[0].Number != 1 || st.Candidates[0].Action != "reported" {
		t.Fatalf("candidates %+v", st.Candidates)
	}
}

func TestWatchSkipsIssuesPastMaxAge(t *testing.T) {
	e := newEnv(t, `, "watch": {"graceSeconds": 0}`)
	var out strings.Builder
	e.eng.Out = &out
	e.updateWorld(func(w *world) { w.Created = time.Now().UTC().Add(-7 * time.Hour) })
	if err := e.eng.Watch(context.Background(), WatchOptions{Once: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "new candidate") {
		t.Fatalf("old issue reported as new:\n%s", out.String())
	}
	st, _, _ := e.eng.Store.LoadWatch()
	if len(st.Candidates) != 1 || !strings.Contains(strings.Join(st.Candidates[0].Excluded, " "), "max age") {
		t.Fatalf("candidates %+v", st.Candidates)
	}
}

func TestWatchReloadsConfigEachPass(t *testing.T) {
	e := newEnv(t, `, "watch": {"graceSeconds": 0}`)
	var out strings.Builder
	e.eng.Out = &out
	e.updateWorld(func(w *world) { w.Created = time.Now().UTC().Add(-7 * time.Hour) })
	// The edited config lifts the max age: this pass must use it.
	edited := *e.cfg
	edited.Profiles = map[string]profiles.Profile{}
	for id, p := range e.cfg.Profiles {
		p.Scan.MaxAgeHours = 0
		edited.Profiles[id] = p
	}
	edited.Config.Gates = map[string]string{"claim": "confirm"}
	reload := func() (*config.Loaded, error) { return &edited, nil }
	if err := e.eng.Watch(context.Background(), WatchOptions{Once: true, Reload: reload}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "config changed") || !strings.Contains(out.String(), "new candidate example/demo#1") {
		t.Fatalf("edited config not used:\n%s", out.String())
	}
	if e.eng.Cfg != &edited || e.eng.Cfg.GateFor("claim") != config.GateConfirm {
		t.Fatal("engine keeps the old config")
	}
}

func TestWatchReloadKeepsLastGoodConfig(t *testing.T) {
	e := newEnv(t, "")
	var out strings.Builder
	e.eng.Out = &out
	good := e.eng.Cfg
	fail := errors.New("invalid config:\n  - gates.claim: \"maybe\" must be auto, confirm or off")
	var next *config.Loaded
	var nextErr error
	opt := WatchOptions{Reload: func() (*config.Loaded, error) { return next, nextErr }}

	steps := []struct {
		name     string
		loaded   *config.Loaded
		err      error
		warnings int // total reload warnings printed so far
		want     *config.Loaded
	}{
		{name: "first error is logged", err: fail, warnings: 1, want: good},
		{name: "same error is not logged again", err: fail, warnings: 1, want: good},
		{name: "another error is logged", err: errors.New("decode config: unexpected EOF"), warnings: 2, want: good},
		{name: "a good load replaces the config", loaded: good, warnings: 2, want: good},
		{name: "the first error after a good load is logged again", err: fail, warnings: 3, want: good},
	}
	for _, s := range steps {
		next, nextErr = s.loaded, s.err
		opt.reload(e.eng)
		if got := strings.Count(out.String(), "config reload failed"); got != s.warnings {
			t.Fatalf("%s: %d warnings, want %d:\n%s", s.name, got, s.warnings, out.String())
		}
		if e.eng.Cfg != s.want {
			t.Fatalf("%s: config replaced", s.name)
		}
	}
}

func TestWatchReloadsBeforeBabysitAndDropsUnwatchedRepos(t *testing.T) {
	e := newEnv(t, `, "watch": {"graceSeconds": 0}`)
	unwatched := *e.cfg
	unwatched.Config.Repos = []string{}
	calls := 0
	reload := func() (*config.Loaded, error) {
		calls++
		if calls == 1 {
			return e.cfg, nil // before the scan
		}
		return &unwatched, nil // before the babysit pass
	}
	if err := e.eng.Watch(context.Background(), WatchOptions{Once: true, Reload: reload}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("reloaded %d times, want before the scan and before the babysit pass", calls)
	}
	st, _, _ := e.eng.Store.LoadWatch()
	if len(st.Repos) != 0 || len(st.Candidates) != 0 {
		t.Fatalf("status keeps an unwatched repository: repos %v, candidates %+v", st.Repos, st.Candidates)
	}
}

func TestWatchOnceFailsWhenReloadFails(t *testing.T) {
	e := newEnv(t, `, "watch": {"graceSeconds": 0}`)
	reload := func() (*config.Loaded, error) { return nil, errors.New("decode config: unexpected EOF") }
	err := e.eng.Watch(context.Background(), WatchOptions{Once: true, Reload: reload})
	if err == nil || !strings.Contains(err.Error(), "failed in this pass") {
		t.Fatalf("err=%v", err)
	}
	st, _, _ := e.eng.Store.LoadWatch()
	if len(st.Candidates) != 1 || len(st.Errors) != 1 {
		t.Fatalf("last good config not used or error not logged once: %+v", st)
	}
}

func TestWatchDropsScanResultsOfARepoUnwatchedMidScan(t *testing.T) {
	e := newEnv(t, `, "watch": {"graceSeconds": 0, "autoRun": true}`)
	// The profile now points at another upstream, as a reload between
	// autoRun jobs could leave it.
	moved := *e.cfg
	moved.Profiles = map[string]profiles.Profile{}
	for id, p := range e.cfg.Profiles {
		p.Upstream = "example/other"
		moved.Profiles[id] = p
	}
	newJob := func(context.Context, string, int) (*state.Job, error) {
		e.eng.Cfg = &moved
		return nil, errors.New("not now")
	}
	opt := WatchOptions{NewJob: newJob, status: &watchStatus{store: e.eng.Store}}
	e.eng.scanOnce(context.Background(), &opt)
	st, _, _ := e.eng.Store.LoadWatch()
	if len(st.Candidates) != 0 {
		t.Fatalf("published candidates of a repository scanned at an old upstream: %+v", st.Candidates)
	}
}
