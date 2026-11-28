//go:build unix

package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ErrLocked means another process holds the job's lock.
var ErrLocked = errors.New("job is being handled by another gh-assistant process")

// Lock takes an exclusive, non-blocking lock on job id so `run`, `babysit`
// and `watch` never act on the same job at the same time. The lock is
// released by the returned function or when the process exits.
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
	unlock, err := LockPath(filepath.Join(s.jobsDir(), "."+id+".lock"))
	if errors.Is(err, ErrLocked) {
		return nil, fmt.Errorf("%s: %w", id, ErrLocked)
	}
	return unlock, err
}

// LockPath takes an exclusive, non-blocking lock on the file at path
// (created if missing). It returns ErrLocked if another process holds it.
func LockPath(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
