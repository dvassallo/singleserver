package singleserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	postDeployPruneUntil   = "24h"
	postDeployPruneTimeout = 2 * time.Minute
)

var pruneCommandFunc = runPruneCommand

func runPruneCommand(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	output := strings.TrimSpace(string(out))
	if ctx.Err() == context.DeadlineExceeded {
		return output, fmt.Errorf("%s timed out after %s", name, timeout)
	}
	if err != nil {
		if output == "" {
			output = err.Error()
		}
		return output, fmt.Errorf("%s %s failed: %s", name, strings.Join(args, " "), output)
	}
	return output, nil
}

// tryAcquirePruneLock takes a non-blocking cross-process lock so concurrent
// deploys of different apps do not run overlapping Docker prune commands.
func tryAcquirePruneLock() (func(), bool, error) {
	locksDir := filepath.Join(envDefault("SINGLESERVER_STATE_DIR", "/etc/singleserver"), ".locks")
	if err := os.MkdirAll(locksDir, 0700); err != nil {
		return nil, false, err
	}
	lockPath := filepath.Join(locksDir, ".prune.lock")
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, true, nil
}

// pruneAfterDeploy safely reclaims dangling images and unused build cache older
// than 24h after a successful deploy. Tagged images, images referenced by any
// running or stopped container, volumes, and the local registry are never
// touched. Failures are only logged and never fail a deploy.
func (m *DeployManager) pruneAfterDeploy(runID string, logf func(string, ...any)) {
	unlock, acquired, err := tryAcquirePruneLock()
	if err != nil {
		logf("[deploy:%s] prune skipped: %v", runID, err)
		return
	}
	if !acquired {
		return
	}
	defer unlock()

	start := time.Now()
	imagesReclaimed := "err"
	if out, err := pruneCommandFunc(postDeployPruneTimeout, "docker", "image", "prune", "-f", "--filter", "until="+postDeployPruneUntil); err != nil {
		logf("[deploy:%s] prune dangling images error: %v", runID, err)
	} else {
		imagesReclaimed = parseReclaimedSpace(out)
	}

	builderReclaimed := "err"
	if out, err := pruneCommandFunc(postDeployPruneTimeout, "docker", "builder", "prune", "-f", "--filter", "until="+postDeployPruneUntil); err != nil {
		logf("[deploy:%s] prune build cache error: %v", runID, err)
	} else {
		builderReclaimed = parseReclaimedSpace(out)
	}

	logf("[deploy:%s] prune images=%s builder=%s duration_ms=%d", runID, imagesReclaimed, builderReclaimed, time.Since(start).Milliseconds())
}

func parseReclaimedSpace(output string) string {
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if rest, ok := strings.CutPrefix(line, "Total reclaimed space:"); ok {
			if val := strings.TrimSpace(rest); val != "" {
				return val
			}
		}
		if rest, ok := strings.CutPrefix(line, "Total:"); ok {
			if val := strings.TrimSpace(rest); val != "" {
				return val
			}
		}
	}
	return "0B"
}
