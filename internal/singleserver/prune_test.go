package singleserver

import (
	"bytes"
	"errors"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPruneAfterDeployRunsSafeDockerPruneCommands(t *testing.T) {
	t.Setenv("SINGLESERVER_STATE_DIR", t.TempDir())

	orig := pruneCommandFunc
	t.Cleanup(func() { pruneCommandFunc = orig })

	var calls [][]string
	pruneCommandFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) >= 2 && args[0] == "image" {
			return "Deleted Images:\nTotal reclaimed space: 128MB\n", nil
		}
		return "ID\tRECLAIMABLE\tSIZE\nTotal:\t1.2GB\n", nil
	}

	var logs bytes.Buffer
	m := &DeployManager{logger: log.New(&logs, "", 0)}
	m.pruneAfterDeploy("api-1", m.logger.Printf)

	want := [][]string{
		{"docker", "image", "prune", "-f", "--filter", "until=24h"},
		{"docker", "builder", "prune", "-f", "--filter", "until=24h"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %#v, want %#v", calls, want)
	}
	for _, call := range calls {
		joined := strings.Join(call, " ")
		for _, forbidden := range []string{"-a", "--all", "volume", "system", "container", "registry"} {
			for _, tok := range call {
				if tok == forbidden {
					t.Fatalf("unsafe token %q in prune command %q", forbidden, joined)
				}
			}
		}
	}
	if !strings.Contains(logs.String(), "[deploy:api-1] prune images=128MB builder=1.2GB") {
		t.Fatalf("missing prune summary log:\n%s", logs.String())
	}
}

func TestPruneAfterDeployContinuesWhenOneCommandFails(t *testing.T) {
	t.Setenv("SINGLESERVER_STATE_DIR", t.TempDir())

	orig := pruneCommandFunc
	t.Cleanup(func() { pruneCommandFunc = orig })

	var calls []string
	pruneCommandFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		if len(args) >= 1 && args[0] == "image" {
			return "", errors.New("docker image prune failed")
		}
		return "Total:\t42MB\n", nil
	}

	var logs bytes.Buffer
	m := &DeployManager{logger: log.New(&logs, "", 0)}
	m.logger.Printf("[deploy:api-2] success total_ms=500")
	m.pruneAfterDeploy("api-2", m.logger.Printf)

	if len(calls) != 2 {
		t.Fatalf("expected both prune commands to run even when first fails, got %#v", calls)
	}
	if !strings.Contains(logs.String(), "prune dangling images error") || !strings.Contains(logs.String(), "prune images=err builder=42MB") {
		t.Fatalf("unexpected logs:\n%s", logs.String())
	}

	// Ensure prune log lines after success do not break lastDeployStatusFromJournal.
	status, detail := lastDeployStatusFromJournal("api", logs.String())
	if status != "ok" || detail != "success total_ms=500" {
		t.Fatalf("lastDeployStatusFromJournal = (%q, %q), want (ok, success total_ms=500)", status, detail)
	}
}

func TestPruneAfterDeploySkipsWhenAlreadyLocked(t *testing.T) {
	t.Setenv("SINGLESERVER_STATE_DIR", t.TempDir())

	unlock, acquired, err := tryAcquirePruneLock()
	if err != nil || !acquired {
		t.Fatalf("expected initial prune lock acquisition, acquired=%v err=%v", acquired, err)
	}
	defer unlock()

	orig := pruneCommandFunc
	t.Cleanup(func() { pruneCommandFunc = orig })
	called := false
	pruneCommandFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
		called = true
		return "", nil
	}

	var logs bytes.Buffer
	m := &DeployManager{logger: log.New(&logs, "", 0)}
	m.pruneAfterDeploy("api-3", m.logger.Printf)
	if called {
		t.Fatal("expected prune to be skipped while another prune holds the lock")
	}
}
