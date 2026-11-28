// Package state persists jobs under <home>/jobs with atomic writes and a
// schema version.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
)

// SchemaVersion is the job file format written by this build. Files with a
// newer version are refused rather than silently downgraded.
const SchemaVersion = 1

// Stages in pipeline order.
var Stages = []string{"triage", "claim", "implement", "review", "submit", "babysit", "done"}

// Job is one issue's pipeline run.
type Job struct {
	Schema   int    `json:"schema"`
	ID       string `json:"id"`
	Repo     string `json:"repo"`
	Upstream string `json:"upstream"`
	Issue    int    `json:"issue"`
	Title    string `json:"title,omitempty"`
	Stage    string `json:"stage"`
	// Executions are pinned per role when the job is queued.
	Executions map[string]agents.Execution   `json:"executions"`
	Fallbacks  map[string][]agents.Execution `json:"fallbacks,omitempty"`
	Worktree   string                        `json:"worktree"`
	Branch     string                        `json:"branch"`
	ClaimText  string                        `json:"claimText,omitempty"`
	Verify     []string                      `json:"verify,omitempty"`
	PRTemplate string                        `json:"prTemplate,omitempty"`
	PR         int                           `json:"pr,omitempty"`
	Rounds     int                           `json:"reviewRounds,omitempty"`
	Log        string                        `json:"log,omitempty"`
	CreatedAt  time.Time                     `json:"createdAt"`
	UpdatedAt  time.Time                     `json:"updatedAt"`
}

// JobID is "<repo>-<issue>", also the file name.
func JobID(repo string, issue int) string { return fmt.Sprintf("%s-%d", repo, issue) }

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*-[0-9]+$`)

func validStage(s string) bool {
	for _, st := range Stages {
		if st == s {
			return true
		}
	}
	return false
}

// Validate checks invariants that every stored job must satisfy.
func (j Job) Validate() error {
	if j.Schema > SchemaVersion {
		return fmt.Errorf("job %s has schema %d, newer than this build (%d)", j.ID, j.Schema, SchemaVersion)
	}
	if j.Schema < 1 {
		return fmt.Errorf("job %s has no schema version", j.ID)
	}
	if !idRe.MatchString(j.ID) || j.ID != JobID(j.Repo, j.Issue) {
		return fmt.Errorf("job id %q does not match repo %q and issue %d", j.ID, j.Repo, j.Issue)
	}
	if !validStage(j.Stage) {
		return fmt.Errorf("job %s has unknown stage %q", j.ID, j.Stage)
	}
	return nil
}

// Store reads and writes <dir>/jobs/*.json.
type Store struct {
	Dir string
}

func (s Store) jobsDir() string { return filepath.Join(s.Dir, "jobs") }

func (s Store) path(id string) string { return filepath.Join(s.jobsDir(), id+".json") }

// List returns all valid jobs sorted by ID; a missing directory is empty.
// Unreadable or invalid files are reported separately and do not hide the
// others.
func (s Store) List() ([]Job, []error) {
	entries, err := os.ReadDir(s.jobsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []error{err}
	}
	var jobs []Job
	var errs []error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		job, err := s.Load(strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		jobs = append(jobs, job)
	}
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].ID < jobs[b].ID })
	return jobs, errs
}

// Load reads one job.
func (s Store) Load(id string) (Job, error) {
	if !idRe.MatchString(id) {
		return Job{}, fmt.Errorf("invalid job id %q", id)
	}
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		return Job{}, err
	}
	var job Job
	if err := json.Unmarshal(data, &job); err != nil {
		return Job{}, fmt.Errorf("%s: %w", s.path(id), err)
	}
	if err := job.Validate(); err != nil {
		return Job{}, fmt.Errorf("%s: %w", s.path(id), err)
	}
	if job.ID != id {
		return Job{}, fmt.Errorf("%s: id %q does not match file name", s.path(id), job.ID)
	}
	return job, nil
}

// Save writes the job atomically, stamping schema and timestamps.
func (s Store) Save(job *Job, now time.Time) error {
	job.Schema = SchemaVersion
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	job.UpdatedAt = now
	if err := job.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWrite(s.path(job.ID), append(data, '\n'), 0o600)
}

// Seen records which issue versions a scan has already reported, keyed by
// issue number with the issue's updatedAt.
type Seen struct {
	Schema int                  `json:"schema"`
	Repo   string               `json:"repo"`
	Issues map[string]time.Time `json:"issues"`
}

var repoRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func (s Store) seenPath(repo string) (string, error) {
	if !repoRe.MatchString(repo) {
		return "", fmt.Errorf("invalid repo id %q", repo)
	}
	return filepath.Join(s.Dir, "seen", repo+".json"), nil
}

// LoadSeen reads <dir>/seen/<repo>.json; missing means nothing seen.
func (s Store) LoadSeen(repo string) (Seen, error) {
	seen := Seen{Schema: SchemaVersion, Repo: repo, Issues: map[string]time.Time{}}
	path, err := s.seenPath(repo)
	if err != nil {
		return seen, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return seen, nil
	}
	if err != nil {
		return seen, err
	}
	if err := json.Unmarshal(data, &seen); err != nil {
		return seen, fmt.Errorf("%s: %w", path, err)
	}
	if seen.Schema > SchemaVersion {
		return seen, fmt.Errorf("%s: schema %d is newer than this build", path, seen.Schema)
	}
	if seen.Issues == nil {
		seen.Issues = map[string]time.Time{}
	}
	return seen, nil
}

// SaveSeen writes the seen file atomically.
func (s Store) SaveSeen(seen Seen) error {
	path, err := s.seenPath(seen.Repo)
	if err != nil {
		return err
	}
	seen.Schema = SchemaVersion
	data, err := json.MarshalIndent(seen, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWrite(path, append(data, '\n'), 0o600)
}

// AtomicWrite writes via a temp file in the same directory, fsyncs it and
// renames it over path, so readers never see a partial file.
func AtomicWrite(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(name, perm); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
