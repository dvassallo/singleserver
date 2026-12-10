package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "singleserver")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	return bin
}

func TestCLIErrorsGoToStderr(t *testing.T) {
	bin := buildTestBinary(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "apps.yml")
	if err := os.WriteFile(configPath, []byte("apps: []\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "unknown command text",
			args:    []string{"not-a-command"},
			wantErr: `unknown command "not-a-command"`,
		},
		{
			name:    "unknown command json",
			args:    []string{"--json", "not-a-command"},
			wantErr: `unknown command "not-a-command"`,
		},
		{
			name:    "missing app json",
			args:    []string{"--non-interactive", "--json", "env", "list", "missing"},
			wantErr: "missing is not configured",
		},
		{
			name:    "bad output flag",
			args:    []string{"--output", "yaml", "list"},
			wantErr: `unknown --output value "yaml"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(bin, tc.args...)
			cmd.Env = append(os.Environ(),
				"SINGLESERVER_CONFIG="+configPath,
				"SINGLESERVER_STATE_DIR="+dir,
			)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
				t.Fatalf("expected exit status 1, got err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.wantErr) {
				t.Fatalf("expected stderr to contain %q, got %q", tc.wantErr, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("expected empty stdout on early CLI error, got %q", stdout.String())
			}
		})
	}
}

func TestCLIJSONSuccessLeavesStderrEmpty(t *testing.T) {
	bin := buildTestBinary(t)
	cmd := exec.Command(bin, "version", "--json")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("unexpected error: %v stderr=%q", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr, got %q", stderr.String())
	}
	if !json.Valid(stdout.Bytes()) {
		t.Fatalf("expected valid json on stdout, got %q", stdout.String())
	}
}
