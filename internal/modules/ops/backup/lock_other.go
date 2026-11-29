//go:build !unix

package backup

import "errors"

// LockFileName is the backup lock in data_dir (not used on this platform).
const LockFileName = ".telltale-backup.lock"

// ErrLocked means another process holds the backup lock.
var ErrLocked = errors.New("the backup lock is held")

// fileLock is a no-op where flock is unavailable; Telltale targets Linux (and macOS for development).
type fileLock struct{}

func acquireLock(string) (*fileLock, error) { return &fileLock{}, nil }
func (l *fileLock) release() error          { return nil }

// Holder always reports a free lock on this platform.
func Holder(string) int { return 0 }

// RequestSnapshot is not supported on this platform.
func RequestSnapshot(string) (int, error) {
	return 0, errors.New("signalling the server is not supported on this platform")
}
