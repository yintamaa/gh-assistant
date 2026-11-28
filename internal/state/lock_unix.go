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
	if err := os.MkdirAll(s.jobsDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.jobsDir(), "."+id+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", id, ErrLocked)
		}
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
