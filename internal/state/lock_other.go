//go:build !unix

package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrLocked means another process holds the job's lock.
var ErrLocked = errors.New("job is being handled by another gh-assistant process")

// Lock takes an exclusive lock on job id by creating a lock file. A crash can
// leave the file behind; delete it by hand after checking no process runs.
func (s Store) Lock(id string) (func(), error) {
	if !idRe.MatchString(id) {
		return nil, fmt.Errorf("invalid job id %q", id)
	}
	return s.lockFile(id)
}

// LockRepo takes the per-repository lock held while checking the claim limit
// and posting a claim, so two jobs cannot both take the last slot.
func (s Store) LockRepo(repo string) (func(), error) {
	if !repoRe.MatchString(repo) {
		return nil, fmt.Errorf("invalid repo id %q", repo)
	}
	return s.lockFile("repo-" + repo)
}

func (s Store) lockFile(id string) (func(), error) {
	if err := os.MkdirAll(s.jobsDir(), 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(s.jobsDir(), "."+id+".lock")
	unlock, err := LockPath(path)
	if errors.Is(err, ErrLocked) {
		return nil, fmt.Errorf("%s: %w (remove %s if no process is running)", id, ErrLocked, path)
	}
	return unlock, err
}

// LockPath takes an exclusive lock by creating the file at path; it returns
// ErrLocked if the file exists.
func LockPath(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil, ErrLocked
	}
	if err != nil {
		return nil, err
	}
	f.Close()
	return func() { _ = os.Remove(path) }, nil
}
