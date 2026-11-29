//go:build unix

package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// LockFileName is the backup lock in data_dir. The process that replicates (the server, or a one-shot backup
// command) holds an exclusive flock on it and writes its PID into it.
const LockFileName = ".telltale-backup.lock"

// ErrLocked means another process (normally the running server) holds the backup lock.
var ErrLocked = errors.New("the backup lock is held")

type fileLock struct{ f *os.File }

func acquireLock(dataDir string) (*fileLock, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, LockFileName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open backup lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		pid := readPID(path)
		if pid > 0 {
			return nil, fmt.Errorf("%w by process %d (is `telltale serve` running? stop it first)", ErrLocked, pid)
		}
		return nil, fmt.Errorf("%w (is `telltale serve` running? stop it first)", ErrLocked)
	}
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return &fileLock{f: f}, nil
}

func (l *fileLock) release() error {
	if l == nil || l.f == nil {
		return nil
	}
	_ = l.f.Truncate(0)
	err := syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	return errors.Join(err, l.f.Close())
}

func readPID(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return pid
}

// Holder returns the PID of the process holding the backup lock in dataDir, or 0 when it is free.
func Holder(dataDir string) int {
	l, err := acquireLock(dataDir)
	if err == nil {
		_ = l.release()
		return 0
	}
	if pid := readPID(filepath.Join(dataDir, LockFileName)); pid > 0 {
		return pid
	}
	return -1
}

// RequestSnapshot asks the server holding the backup lock to write a snapshot now (SIGUSR1).
func RequestSnapshot(dataDir string) (int, error) {
	pid := Holder(dataDir)
	if pid <= 0 {
		return 0, errors.New("no running server holds the backup lock")
	}
	if err := syscall.Kill(pid, syscall.SIGUSR1); err != nil {
		return pid, fmt.Errorf("signal server process %d: %w", pid, err)
	}
	return pid, nil
}
