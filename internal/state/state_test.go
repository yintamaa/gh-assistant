package state

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
)

func TestJobRoundTrip(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	job := Job{
		ID: JobID("persona", 42), Repo: "persona", Upstream: "nwverse/persona", Issue: 42, Stage: "triage",
		Executions: map[string]agents.Execution{"implement": {Provider: "codex", Model: "m", Command: "/bin/codex", Effort: "high"}},
		Fallbacks:  map[string][]agents.Execution{"implement": {{Provider: "claude", Model: "o", Command: "/bin/claude"}}},
		Worktree:   "/src/persona-42", Branch: "assistant/42", Verify: []string{"go build ./..."},
	}
	if err := s.Save(&job, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, job) || got.Schema != SchemaVersion || !got.CreatedAt.Equal(now) {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", got, job)
	}
	// Saving again keeps CreatedAt and moves UpdatedAt.
	later := now.Add(time.Hour)
	job.Stage = "claim"
	if err := s.Save(&job, later); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Load(job.ID); !got.CreatedAt.Equal(now) || !got.UpdatedAt.Equal(later) || got.Stage != "claim" {
		t.Fatalf("%+v", got)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Dir, "jobs"))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestListEmptyAndInvalid(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	jobs, errs := s.List()
	if len(jobs) != 0 || len(errs) != 0 {
		t.Fatalf("jobs=%v errs=%v", jobs, errs)
	}
	now := time.Now().UTC()
	for _, issue := range []int{2, 1} {
		j := Job{ID: JobID("botmux", issue), Repo: "botmux", Issue: issue, Stage: "triage"}
		if err := s.Save(&j, now); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(s.Dir, "jobs")
	files := map[string]string{
		"botmux-3.json":  `{"schema":99,"id":"botmux-3","repo":"botmux","issue":3,"stage":"triage"}`,
		"botmux-4.json":  `not json`,
		"botmux-5.json":  `{"schema":1,"id":"botmux-6","repo":"botmux","issue":6,"stage":"triage"}`,
		"botmux-7.json":  `{"schema":1,"id":"botmux-7","repo":"botmux","issue":7,"stage":"shipping"}`,
		"notes.txt":      "ignored",
		"botmux-8.json~": "ignored",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	jobs, errs = s.List()
	if len(jobs) != 2 || jobs[0].ID != "botmux-1" || jobs[1].ID != "botmux-2" {
		t.Fatalf("jobs=%+v", jobs)
	}
	if len(errs) != 4 {
		t.Fatalf("errs=%v", errs)
	}
	if !strings.Contains(errorsText(errs), "newer than this build") {
		t.Fatalf("future schema not reported: %v", errs)
	}
}

func errorsText(errs []error) string {
	var b strings.Builder
	for _, e := range errs {
		b.WriteString(e.Error() + "\n")
	}
	return b.String()
}

func TestSaveRejectsInvalid(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	for _, j := range []Job{
		{ID: "../evil-1", Repo: "../evil", Issue: 1, Stage: "triage"},
		{ID: "persona-1", Repo: "persona", Issue: 2, Stage: "triage"},
		{ID: "persona-1", Repo: "persona", Issue: 1, Stage: "nope"},
	} {
		if err := s.Save(&j, time.Now()); err == nil {
			t.Fatalf("accepted %+v", j)
		}
	}
	if _, err := s.Load("../../etc/passwd"); err == nil {
		t.Fatal("path traversal accepted")
	}
}

func TestSeenRoundTrip(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	seen, err := s.LoadSeen("botmux")
	if err != nil || len(seen.Issues) != 0 {
		t.Fatalf("seen=%+v err=%v", seen, err)
	}
	ts := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	seen.Issues["12"] = ts
	if err := s.SaveSeen(seen); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadSeen("botmux")
	if err != nil || !got.Issues["12"].Equal(ts) {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if _, err := s.LoadSeen("../x"); err == nil {
		t.Fatal("bad repo id accepted")
	}
}

func TestLockIsExclusive(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	unlock, err := s.Lock("demo-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lock("demo-1"); err == nil {
		t.Fatal("second lock acquired")
	}
	other, err := s.Lock("demo-2")
	if err != nil {
		t.Fatalf("lock on another job: %v", err)
	}
	other()
	unlock()
	again, err := s.Lock("demo-1")
	if err != nil {
		t.Fatalf("lock after unlock: %v", err)
	}
	again()
	if jobs, errs := s.List(); len(jobs) != 0 || len(errs) != 0 {
		t.Fatalf("lock files listed as jobs: %v %v", jobs, errs)
	}
}
