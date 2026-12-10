package singleserver

import (
	"bytes"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeployRunLoggerWritesPerAppLogAndPreservesBaseLogger(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SINGLESERVER_STATE_DIR", dir)

	var baseBuf bytes.Buffer
	base := log.New(&baseBuf, "", 0)
	runLog := newDeployRunLogger(base, "api")
	runLog.Printf("[deploy:api-manual-1] start acme/api@abc (main) -> api")
	runLog.Print("[deploy:api-manual-1] out: building")
	runLog.Printf("[deploy:api-manual-1] success total_ms=420")
	runLog.Close()

	if !strings.Contains(baseBuf.String(), "[deploy:api-manual-1] success total_ms=420") {
		t.Fatalf("missing base log output:\n%s", baseBuf.String())
	}

	logPath := appDeployLogPath("api")
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("expected deploy log file %s: %v", logPath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", perm)
	}

	lines, ok, err := readAppDeployLogLines("api", 200)
	if err != nil || !ok {
		t.Fatalf("readAppDeployLogLines failed: ok=%v err=%v", ok, err)
	}
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines, got %#v", lines)
	}
	if !strings.Contains(lines[2], "[deploy:api-manual-1] success total_ms=420") {
		t.Fatalf("unexpected last line: %q", lines[2])
	}
}

func TestDeployLogRotationAndTailAcrossRotatedFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SINGLESERVER_STATE_DIR", dir)

	logPath := appDeployLogPath("api")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// Seed a file at >= maxDeployLogBytes ending with an outcome line.
	padding := strings.Repeat("2026/12/10 01:00:00.000000 [deploy:api-1] out: line\n", maxDeployLogBytes/50+1)
	seed := padding + "2026/12/10 01:00:01.000000 [deploy:api-1] success total_ms=999\n"
	if err := os.WriteFile(logPath, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	// Opening for a new deploy should rotate the old log to .log.1.
	runLog := newDeployRunLogger(nil, "api")
	runLog.Printf("[deploy:api-2] start acme/api@def (main) -> api")
	runLog.Close()

	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated log %s.1: %v", logPath, err)
	}

	// Reading up to 10 lines should include the previous deploy's outcome from .log.1 plus the new start line.
	lines, ok, err := readAppDeployLogLines("api", 10)
	if err != nil || !ok {
		t.Fatalf("readAppDeployLogLines failed: ok=%v err=%v", ok, err)
	}
	if len(lines) != 10 {
		t.Fatalf("expected 10 lines, got %d", len(lines))
	}
	if !strings.Contains(lines[len(lines)-2], "success total_ms=999") {
		t.Fatalf("expected rotated outcome line before new start, got %q", lines[len(lines)-2])
	}
	if !strings.Contains(lines[len(lines)-1], "[deploy:api-2] start") {
		t.Fatalf("expected new start line last, got %q", lines[len(lines)-1])
	}

	// While deploy 2 is in progress (no outcome yet), lastDeployStatusForApp still finds deploy 1's outcome in .log.1.
	status, detail := lastDeployStatusForApp("api", "")
	if status != "ok" || detail != "success total_ms=999" {
		t.Fatalf("lastDeployStatusForApp = (%q, %q), want (ok, success total_ms=999)", status, detail)
	}
}

func TestCLILogsPrefersDeployLogFilesAndFallsBackToJournal(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "apps.yml")
	t.Setenv("SINGLESERVER_CONFIG", configPath)
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	if err := os.WriteFile(configPath, []byte("apps:\n  - acme/api\n  - acme/web\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	origOutput := commandOutputFunc
	t.Cleanup(func() { commandOutputFunc = origOutput })

	journalCalls := 0
	commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
		journalCalls++
		return "2026-12-10T01:00:00Z host singleserverd[1]: [deploy:api-old] success total_ms=111\n", nil
	}

	// Before any per-app deploy log exists, cliLogs falls back to journalctl.
	var out bytes.Buffer
	if err := cliLogs([]string{"api"}, &out); err != nil {
		t.Fatal(err)
	}
	if journalCalls != 1 || !strings.Contains(out.String(), "[deploy:api-old] success total_ms=111") {
		t.Fatalf("expected journal fallback, calls=%d out=%q", journalCalls, out.String())
	}

	// Write deploy logs for both apps (simulating CLI/external-agent deploys).
	if err := os.MkdirAll(deployLogsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appDeployLogPath("api"), []byte(
		"2026/12/10 02:00:01.000000 [deploy:api-manual-1] start acme/api@111 (main) -> api\n"+
			"2026/12/10 02:00:03.000000 [deploy:api-manual-1] success total_ms=2000\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appDeployLogPath("web"), []byte(
		"2026/12/10 02:00:02.000000 [deploy:web-manual-1] success total_ms=1500\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	// Per-app logs come from file without calling journalctl.
	out.Reset()
	if err := cliLogs([]string{"api"}, &out); err != nil {
		t.Fatal(err)
	}
	if journalCalls != 1 {
		t.Fatalf("expected no journalctl call when app deploy log exists, got %d", journalCalls)
	}
	if !strings.Contains(out.String(), "[deploy:api-manual-1] success total_ms=2000") {
		t.Fatalf("unexpected api log output:\n%s", out.String())
	}

	// All-apps logs merge per-app files chronologically without calling journalctl.
	out.Reset()
	if err := cliLogs(nil, &out); err != nil {
		t.Fatal(err)
	}
	if journalCalls != 1 {
		t.Fatalf("expected no journalctl call when deploy logs exist, got %d", journalCalls)
	}
	allLines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(allLines) != 3 {
		t.Fatalf("expected 3 merged lines, got %#v", allLines)
	}
	if !strings.Contains(allLines[0], "api-manual-1] start") || !strings.Contains(allLines[1], "web-manual-1]") || !strings.Contains(allLines[2], "api-manual-1] success") {
		t.Fatalf("expected chronological merge, got:\n%s", out.String())
	}

	// --daemon always queries journalctl even when deploy log files exist.
	out.Reset()
	if err := cliLogs([]string{"--daemon"}, &out); err != nil {
		t.Fatal(err)
	}
	if journalCalls != 2 {
		t.Fatalf("expected --daemon to query journalctl, got %d calls", journalCalls)
	}
}

func TestCLILogsFollowUsesTailForAppDeployLog(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "apps.yml")
	t.Setenv("SINGLESERVER_CONFIG", configPath)
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	t.Setenv("SINGLESERVER_EXTERNAL_TRIGGERS", "1")
	if err := os.WriteFile(configPath, []byte("apps:\n  - acme/api\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	origRun := commandRunToWriterFunc
	t.Cleanup(func() { commandRunToWriterFunc = origRun })

	var gotName string
	var gotArgs []string
	commandRunToWriterFunc = func(w io.Writer, timeout time.Duration, name string, args ...string) error {
		gotName = name
		gotArgs = args
		return nil
	}

	var out bytes.Buffer
	if err := cliLogs([]string{"api", "--follow"}, &out); err != nil {
		t.Fatal(err)
	}
	if gotName != "tail" || strings.Join(gotArgs, " ") != "-n 200 -F "+appDeployLogPath("api") {
		t.Fatalf("unexpected follow command: %s %v", gotName, gotArgs)
	}
}

func TestLastDeployStatusForAppFallsBackToJournal(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SINGLESERVER_STATE_DIR", dir)

	journal := "[deploy:api-1] failed after 50ms: boom\n"
	status, detail := lastDeployStatusForApp("api", journal)
	if status != "failed" || detail != "failed after 50ms: boom" {
		t.Fatalf("expected journal fallback, got (%q, %q)", status, detail)
	}

	// Once deploy log file has a newer outcome, it wins over journal.
	runLog := newDeployRunLogger(nil, "api")
	runLog.Printf("[deploy:api-manual-2] success total_ms=321")
	runLog.Close()

	status, detail = lastDeployStatusForApp("api", journal)
	if status != "ok" || detail != "success total_ms=321" {
		t.Fatalf("expected deploy log file to win, got (%q, %q)", status, detail)
	}
}
