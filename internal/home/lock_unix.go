//go:build unix

package home

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// AcquireDaemonLock takes an exclusive flock on ~/.trebi/daemon.lock and
// writes this process's pid. On conflict it returns AlreadyRunningError
// without mutating api.json or the store.
func AcquireDaemonLock() (*DaemonLock, error) {
	if err := os.MkdirAll(Base(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(DaemonLockPath(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		held := alreadyRunningFrom(f)
		_ = f.Close()
		return nil, held
	}
	pid := os.Getpid()
	if err := writeLockPID(f, pid); err != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		return nil, err
	}
	return &DaemonLock{f: f, pid: pid}, nil
}

// TryLock takes an exclusive flock on path. ok is false when another holder
// keeps it. The system frees the lock when the process ends. It tries for
// 200 ms, because a reader of the state takes a shared lock for a moment.
func TryLock(path string) (release func(), ok bool, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false, err
	}
	for try := 0; ; try++ {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) || try == 10 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) // the close frees it too
		_ = f.Close()
	}, true, nil
}

func unlockDaemonFile(f *os.File) error {
	if f == nil {
		return nil
	}
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

func inspectDaemonLock() (held bool, pid int, err error) {
	f, err := os.OpenFile(DaemonLockPath(), os.O_RDWR, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return false, 0, nil
		}
		return false, 0, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true, readLockPID(f), nil
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, 0, nil
}
