package singleserver

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	maxDeployLogBytes     = 1 << 20 // 1 MiB per app before rotating to .log.1
	defaultDeployLogLines = 200
)

func deployLogsDir() string {
	return filepath.Join(envDefault("SINGLESERVER_STATE_DIR", "/etc/singleserver"), "logs")
}

func appDeployLogPath(appName string) string {
	return filepath.Join(deployLogsDir(), appName+".log")
}

type linePrinter interface {
	Print(v ...any)
}

type deployRunLogger struct {
	base   *log.Logger
	file   *log.Logger
	closer io.Closer
}

func newDeployRunLogger(base *log.Logger, appName string) *deployRunLogger {
	l := &deployRunLogger{base: base}
	f, err := openAppDeployLog(appName)
	if err == nil {
		l.file = log.New(f, "", log.LstdFlags|log.Lmicroseconds|log.LUTC)
		l.closer = f
	}
	return l
}

func (l *deployRunLogger) Print(v ...any) {
	if l.base != nil {
		l.base.Print(v...)
	}
	if l.file != nil {
		l.file.Print(v...)
	}
}

func (l *deployRunLogger) Printf(format string, v ...any) {
	if l.base != nil {
		l.base.Printf(format, v...)
	}
	if l.file != nil {
		l.file.Printf(format, v...)
	}
}

func (l *deployRunLogger) Close() {
	if l.closer != nil {
		_ = l.closer.Close()
		l.closer = nil
	}
}

func openAppDeployLog(appName string) (*os.File, error) {
	dir := deployLogsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := appDeployLogPath(appName)
	if info, err := os.Stat(path); err == nil && info.Size() >= maxDeployLogBytes {
		_ = os.Rename(path, path+".1")
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}

func ensureAppDeployLogFile(appName string) (string, error) {
	dir := deployLogsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := appDeployLogPath(appName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_ = f.Close()
	return path, nil
}

func readNonEmptyFileLines(path string) ([]string, bool, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	raw := strings.Split(string(body), "\n")
	lines := make([]string, 0, len(raw))
	for _, line := range raw {
		line = strings.TrimRight(line, "\r")
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, len(lines) > 0, nil
}

func readAppDeployLogLines(appName string, limit int) ([]string, bool, error) {
	path := appDeployLogPath(appName)
	current, hasCurrent, err := readNonEmptyFileLines(path)
	if err != nil {
		return nil, false, err
	}
	var combined []string
	if len(current) < limit {
		prev, hasPrev, prevErr := readNonEmptyFileLines(path + ".1")
		if prevErr != nil {
			return nil, false, prevErr
		}
		if hasPrev {
			combined = append(combined, prev...)
		}
	}
	if hasCurrent {
		combined = append(combined, current...)
	}
	if len(combined) == 0 {
		return nil, false, nil
	}
	if limit > 0 && len(combined) > limit {
		combined = combined[len(combined)-limit:]
	}
	return combined, true, nil
}

func readAllDeployLogLines(limit int) ([]string, bool, error) {
	entries, err := os.ReadDir(deployLogsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var all []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".log") {
			continue
		}
		appName := strings.TrimSuffix(entry.Name(), ".log")
		lines, ok, readErr := readAppDeployLogLines(appName, limit)
		if readErr != nil {
			return nil, false, readErr
		}
		if ok {
			all = append(all, lines...)
		}
	}
	if len(all) == 0 {
		return nil, false, nil
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i] < all[j]
	})
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all, true, nil
}

func lastDeployStatusForApp(appName string, journal string) (string, string) {
	if lines, ok, err := readAppDeployLogLines(appName, 1000); err == nil && ok {
		if status, detail := lastDeployStatusFromJournal(appName, strings.Join(lines, "\n")); status != "unknown" {
			return status, detail
		}
	}
	return lastDeployStatusFromJournal(appName, journal)
}
