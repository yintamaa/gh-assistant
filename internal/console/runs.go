package console

import (
	"context"
	"sync"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/bind"
)

// maxRunOutput bounds the engine output kept per action.
const maxRunOutput = 16 << 10

// runView is an action started from the console.
type runView struct {
	Action     string    `json:"action"`
	Running    bool      `json:"running"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitempty"`
	Error      string    `json:"error,omitempty"`
	Output     string    `json:"output,omitempty"`
}

// tail keeps the last bytes of an action's output.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > maxRunOutput {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-maxRunOutput:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

type run struct {
	view runView
	out  *tail
}

// runs tracks one action per job. The job's own lock (taken by the engine)
// is what keeps the console, `run` and `watch` apart; this only stops the
// console from starting a second action it would refuse anyway.
type runs struct {
	mu   sync.Mutex
	byID map[string]*run
	wg   sync.WaitGroup
}

func newRuns() *runs { return &runs{byID: map[string]*run{}} }

// start runs fn in the background unless an action for id is running.
func (rs *runs) start(ctx context.Context, id, action string, now func() time.Time, fn func(ctx context.Context, out *tail) error) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if cur, ok := rs.byID[id]; ok && cur.view.Running {
		return false
	}
	r := &run{view: runView{Action: action, Running: true, StartedAt: now().UTC()}, out: &tail{}}
	rs.byID[id] = r
	rs.wg.Add(1)
	go func() {
		defer rs.wg.Done()
		err := fn(ctx, r.out)
		rs.mu.Lock()
		defer rs.mu.Unlock()
		r.view.Running, r.view.FinishedAt = false, now().UTC()
		if err != nil {
			r.view.Error = err.Error()
		}
	}()
	return true
}

func (rs *runs) get(id string) *runView {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r, ok := rs.byID[id]
	if !ok {
		return nil
	}
	v := r.view
	v.Output = r.out.String()
	return &v
}

func (rs *runs) running(id string) bool {
	v := rs.get(id)
	return v != nil && v.Running
}

func (rs *runs) wait() { rs.wg.Wait() }

// drafts holds bind drafts between "draft" and "save", so what is saved is
// exactly what was shown.
type drafts struct {
	mu   sync.Mutex
	byID map[string]draftEntry
}

type draftEntry struct {
	draft *bind.Draft
	at    time.Time
}

const (
	maxDrafts = 16
	draftTTL  = 30 * time.Minute
)

func newDrafts() *drafts { return &drafts{byID: map[string]draftEntry{}} }

func (d *drafts) put(id string, dr *bind.Draft, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, v := range d.byID {
		if now.Sub(v.at) > draftTTL || len(d.byID) >= maxDrafts {
			delete(d.byID, k)
		}
	}
	d.byID[id] = draftEntry{draft: dr, at: now}
}

func (d *drafts) take(id string, now time.Time) *bind.Draft {
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.byID[id]
	if !ok || now.Sub(e.at) > draftTTL {
		return nil
	}
	return e.draft
}

func (d *drafts) drop(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.byID, id)
}

// agentsCache keeps one catalog reader (detected CLIs and live model lists)
// until the page asks for a refresh; reading catalogs starts processes.
type agentsCache struct {
	mu       sync.Mutex
	catalogs *agents.Catalogs
	at       time.Time
}

func (c *agentsCache) get(fresh func() *agents.Catalogs, refresh bool, now time.Time) (*agents.Catalogs, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.catalogs == nil || refresh {
		c.catalogs, c.at = fresh(), now
	}
	return c.catalogs, c.at
}
