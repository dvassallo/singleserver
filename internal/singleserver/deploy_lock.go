package singleserver

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// acquireAppDeployLock acquires an advisory exclusive file lock for an app so
// concurrent CLI and daemon deploys for the same app serialize safely.
func acquireAppDeployLock(appName string) (func(), error) {
	locksDir := filepath.Join(envDefault("SINGLESERVER_STATE_DIR", "/etc/singleserver"), ".locks")
	if err := os.MkdirAll(locksDir, 0700); err != nil {
		return nil, fmt.Errorf("create deploy lock dir: %w", err)
	}
	lockPath := filepath.Join(locksDir, appName+".lock")
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open deploy lock %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock %s: %w", lockPath, err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}
