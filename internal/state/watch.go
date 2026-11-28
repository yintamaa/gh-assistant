package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// WatchHeartbeat is how often a running `watch` refreshes its status file;
// a status older than WatchStale means watch is no longer running.
const (
	WatchHeartbeat = 15 * time.Second
	WatchStale     = 3 * WatchHeartbeat
)

// WatchCandidate is one issue the last scan of a repository looked at.
type WatchCandidate struct {
	Repo     string   `json:"repo"`
	Number   int      `json:"number"`
	Title    string   `json:"title"`
	URL      string   `json:"url,omitempty"`
	Score    int      `json:"score"`
	Excluded []string `json:"excluded,omitempty"`
	Seen     bool     `json:"seen,omitempty"`
	// Action is what watch did: reported, started, failed, or empty when
	// the issue was skipped (excluded, seen before, or already a job).
	Action string `json:"action,omitempty"`
	Job    string `json:"job,omitempty"`
}

// WatchError is one failed operation in a watch pass.
type WatchError struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

// WatchStatus is written by `watch` to <home>/watch.json: a heartbeat while
// it runs, the last scan and babysit pass, and what the last scan found.
type WatchStatus struct {
	Schema         int              `json:"schema"`
	PID            int              `json:"pid"`
	StartedAt      time.Time        `json:"startedAt"`
	HeartbeatAt    time.Time        `json:"heartbeatAt"`
	StoppedAt      time.Time        `json:"stoppedAt,omitempty"`
	Repos          []string         `json:"repos"`
	ScanSeconds    int              `json:"scanSeconds"`
	BabysitSeconds int              `json:"babysitSeconds"`
	AutoRun        bool             `json:"autoRun,omitempty"`
	LastScan       time.Time        `json:"lastScan,omitempty"`
	LastBabysit    time.Time        `json:"lastBabysit,omitempty"`
	Candidates     []WatchCandidate `json:"candidates,omitempty"`
	Errors         []WatchError     `json:"errors,omitempty"`
}

// Running reports whether the watch process that wrote the status is still
// alive, judged by its heartbeat.
func (w WatchStatus) Running(now time.Time) bool {
	return !w.HeartbeatAt.IsZero() && w.StoppedAt.IsZero() && now.Sub(w.HeartbeatAt) < WatchStale
}

func (s Store) watchPath() string { return filepath.Join(s.Dir, "watch.json") }

// LoadWatch reads the watch status; ok is false when watch never ran.
func (s Store) LoadWatch() (st WatchStatus, ok bool, err error) {
	data, err := os.ReadFile(s.watchPath())
	if errors.Is(err, os.ErrNotExist) {
		return st, false, nil
	}
	if err != nil {
		return st, false, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, false, fmt.Errorf("%s: %w", s.watchPath(), err)
	}
	if st.Schema > SchemaVersion {
		return st, false, fmt.Errorf("%s: schema %d is newer than this build", s.watchPath(), st.Schema)
	}
	return st, true, nil
}

// SaveWatch writes the watch status atomically.
func (s Store) SaveWatch(st WatchStatus) error {
	st.Schema = SchemaVersion
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWrite(s.watchPath(), append(data, '\n'), 0o600)
}
