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
// newer version are refused rather than silently downgraded; version 1 files
// (phase 1 plans) are read and upgraded on the next save.
const SchemaVersion = 2

// Stages in pipeline order.
var Stages = []string{"triage", "claim", "worktree", "implement", "review", "submit", "babysit", "done"}

// Job statuses.
const (
	StatusActive    = "active"    // runnable; Stage is the next stage to run
	StatusWaiting   = "waiting"   // a confirm gate is waiting for approval
	StatusBlocked   = "blocked"   // needs a human; Reason says why
	StatusDiscarded = "discarded" // triage or a filter decided not to do it
	StatusAbandoned = "abandoned" // given up after claiming
	StatusDone      = "done"      // merged or closed and cleaned up
)

var statuses = map[string]bool{"": true, StatusActive: true, StatusWaiting: true, StatusBlocked: true, StatusDiscarded: true, StatusAbandoned: true, StatusDone: true}

// Terminal reports whether no further stage will run.
func (j Job) Terminal() bool {
	return j.Status == StatusDiscarded || j.Status == StatusAbandoned || j.Status == StatusDone
}

// Intent states.
const (
	IntentPending  = "pending"  // recorded before the write; outcome unknown until read back
	IntentDone     = "done"     // performed and confirmed by read-back
	IntentMismatch = "mismatch" // performed but read-back disagreed; a human must look
)

// Intent is one external write. It is persisted before the write is
// performed and completed only after a read-back confirms it, so a crash
// between the two never leads to a duplicate: the next run reads back first.
type Intent struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`   // issue-comment, pr-comment, push, pr-create
	Target    string    `json:"target"` // owner/repo#N, remote:branch
	Expect    string    `json:"expect,omitempty"`
	State     string    `json:"state"`
	Receipt   string    `json:"receipt,omitempty"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	DoneAt    time.Time `json:"doneAt,omitempty"`
}

// Triage is the triage agent's verdict.
type Triage struct {
	Fit      bool     `json:"fit"`
	Reason   string   `json:"reason"`
	Location []string `json:"location"`
	Size     string   `json:"size"`
	Plan     string   `json:"plan"`
	ETA      string   `json:"eta"`
	// Risk and RiskReason are the agent's own grading (P0, P1, P2); the
	// job's assessed level is Job.Risk.
	Risk       string `json:"risk,omitempty"`
	RiskReason string `json:"riskReason,omitempty"`
}

// Risk is a job's assessed risk level (internal/risk) and why. It is set at
// triage and raised from the diff before submit; it never goes down.
type Risk struct {
	Level   string   `json:"level"`
	Reasons []string `json:"reasons,omitempty"`
	// DiffSHA is the commit whose diff was last assessed.
	DiffSHA string `json:"diffSHA,omitempty"`
}

// Finding is one review finding.
type Finding struct {
	Severity string `json:"severity"` // P0..P3
	Title    string `json:"title"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// Attempt records one agent call.
type Attempt struct {
	Role   string    `json:"role"`
	Agent  string    `json:"agent"`
	At     time.Time `json:"at"`
	OK     bool      `json:"ok"`
	Error  string    `json:"error,omitempty"`
	LogRef string    `json:"log,omitempty"`
	// Usage is the tokens the call reported; nil when it reported none.
	Usage *agents.Usage `json:"usage,omitempty"`
	// ByModel splits Usage by model when the call used more than one.
	ByModel map[string]agents.Usage `json:"byModel,omitempty"`
	// Session lists hashes of session logs the call left (codex review),
	// so the usage index does not count them a second time.
	Session string `json:"session,omitempty"`
}

// Usage adds up the tokens of every recorded agent call.
func (j *Job) Usage() agents.Usage {
	var u agents.Usage
	for _, a := range j.Attempts {
		if a.Usage != nil {
			u.Add(*a.Usage)
		}
	}
	return u
}

// Event is one line of the job's history.
type Event struct {
	At      time.Time `json:"at"`
	Stage   string    `json:"stage"`
	Message string    `json:"message"`
}

// ClaimState tracks the claim comment.
type ClaimState struct {
	URL       string    `json:"url,omitempty"`
	PostedAt  time.Time `json:"postedAt,omitempty"`
	RenewedAt time.Time `json:"renewedAt,omitempty"`
	Renewals  int       `json:"renewals,omitempty"`
}

// BabysitState tracks what babysit has already handled.
type BabysitState struct {
	LastCheck time.Time `json:"lastCheck,omitempty"`
	// Handled holds IDs of review comments, threads and check runs already
	// acted on.
	Handled []string `json:"handled,omitempty"`
	// Pending is a comment batch whose fix is committed but whose push or
	// reply has not been confirmed yet.
	Pending *PendingFix `json:"pending,omitempty"`
	// PR is what the last pass saw on the pull request.
	PR *PRSummary `json:"pr,omitempty"`
}

// PendingFix lets babysit finish a review-comment fix after an interruption.
type PendingFix struct {
	Keys    []string `json:"keys"`
	Reply   string   `json:"reply,omitempty"`
	ReplyID string   `json:"replyID"`
	SHA     string   `json:"sha"`
}

// Job is one issue's pipeline run.
type Job struct {
	Schema   int    `json:"schema"`
	ID       string `json:"id"`
	Repo     string `json:"repo"`
	Upstream string `json:"upstream"`
	Issue    int    `json:"issue"`
	Title    string `json:"title,omitempty"`
	Stage    string `json:"stage"`
	Status   string `json:"status,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// Executions are pinned per role when the job is queued.
	Executions map[string]agents.Execution   `json:"executions"`
	Fallbacks  map[string][]agents.Execution `json:"fallbacks,omitempty"`
	// Implementer is the agent that last changed the code; review prefers
	// agents other than it.
	Implementer *agents.Execution `json:"implementer,omitempty"`
	Worktree    string            `json:"worktree"`
	Branch      string            `json:"branch"`
	ClaimText   string            `json:"claimText,omitempty"`
	Verify      []string          `json:"verify,omitempty"`
	PRTemplate  string            `json:"prTemplate,omitempty"`
	PR          int               `json:"pr,omitempty"`
	PRURL       string            `json:"prURL,omitempty"`
	ForkOwner   string            `json:"forkOwner,omitempty"`
	HeadSHA     string            `json:"headSHA,omitempty"`
	// ReviewedSHA is the commit the last clean review saw; submit re-reviews
	// when the branch moved for any reason other than a clean merge.
	ReviewedSHA string `json:"reviewedSHA,omitempty"`
	// BranchCreated records that this job created its branch; an existing
	// branch of the same name is only reused when it did.
	BranchCreated bool `json:"branchCreated,omitempty"`
	// VerifiedSHA is the last commit whose verify commands passed.
	VerifiedSHA string `json:"verifiedSHA,omitempty"`
	// Artifacts are untracked files the pipeline's own verify runs left in
	// the worktree; any other untracked file stops a resumed stage.
	Artifacts []string      `json:"artifacts,omitempty"`
	Rounds    int           `json:"reviewRounds,omitempty"`
	Log       string        `json:"log,omitempty"`
	Triage    *Triage       `json:"triage,omitempty"`
	Risk      *Risk         `json:"risk,omitempty"`
	Claim     *ClaimState   `json:"claim,omitempty"`
	Findings  []Finding     `json:"findings,omitempty"`
	Summary   string        `json:"summary,omitempty"`
	CommitMsg string        `json:"commitMessage,omitempty"`
	PRTitle   string        `json:"prTitle,omitempty"`
	Intents   []Intent      `json:"intents,omitempty"`
	Attempts  []Attempt     `json:"attempts,omitempty"`
	Events    []Event       `json:"events,omitempty"`
	Babysit   *BabysitState `json:"babysit,omitempty"`
	// Gate is the confirm gate the job is waiting at (or was last asked).
	Gate      *Gate     `json:"gate,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// maxEvents bounds the history kept in the job file.
const maxEvents = 200

// Note appends an event.
func (j *Job) Note(now time.Time, stage, format string, args ...any) {
	j.Events = append(j.Events, Event{At: now, Stage: stage, Message: fmt.Sprintf(format, args...)})
	if len(j.Events) > maxEvents {
		j.Events = j.Events[len(j.Events)-maxEvents:]
	}
}

// Intent returns the intent with id, or nil.
func (j *Job) Intent(id string) *Intent {
	for i := range j.Intents {
		if j.Intents[i].ID == id {
			return &j.Intents[i]
		}
	}
	return nil
}

// AddIntent records a pending intent (replacing a previous one with the same
// ID that did not complete).
func (j *Job) AddIntent(in Intent) *Intent {
	in.State = IntentPending
	if cur := j.Intent(in.ID); cur != nil {
		*cur = in
		return cur
	}
	j.Intents = append(j.Intents, in)
	return &j.Intents[len(j.Intents)-1]
}

// Handled reports whether babysit already acted on key.
func (j *Job) Handled(key string) bool {
	if j.Babysit == nil {
		return false
	}
	for _, h := range j.Babysit.Handled {
		if h == key {
			return true
		}
	}
	return false
}

// MarkHandled records key as handled.
func (j *Job) MarkHandled(key string) {
	if j.Babysit == nil {
		j.Babysit = &BabysitState{}
	}
	if !j.Handled(key) {
		j.Babysit.Handled = append(j.Babysit.Handled, key)
	}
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
	if !statuses[j.Status] {
		return fmt.Errorf("job %s has unknown status %q", j.ID, j.Status)
	}
	for _, in := range j.Intents {
		if in.ID == "" || (in.State != IntentPending && in.State != IntentDone && in.State != IntentMismatch) {
			return fmt.Errorf("job %s has an invalid intent %+v", j.ID, in)
		}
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

// HoldsClaim reports whether the job has a posted claim that is still live.
func (j Job) HoldsClaim() bool {
	return !j.Terminal() && j.Claim != nil && !j.Claim.PostedAt.IsZero()
}

// ReservesClaim reports whether the job counts against activeClaimsPerRepo:
// a live claim, or a claim write that has been attempted.
func (j *Job) ReservesClaim() bool {
	if j.HoldsClaim() {
		return true
	}
	// A claim intent in any state counts: pending (outcome unknown) and done
	// (posted, but Claim not saved yet) both mean the slot is taken.
	return !j.Terminal() && j.Intent("claim") != nil
}

// RemoveIntent drops the intent with id.
func (j *Job) RemoveIntent(id string) {
	out := j.Intents[:0]
	for _, in := range j.Intents {
		if in.ID != id {
			out = append(out, in)
		}
	}
	j.Intents = out
}

// ActiveClaims counts the live claims among jobs for repo, excluding the job
// with id skip.
func ActiveClaims(jobs []Job, repo, skip string) int {
	n := 0
	for _, j := range jobs {
		if j.Repo == repo && j.ID != skip && (&j).ReservesClaim() {
			n++
		}
	}
	return n
}
