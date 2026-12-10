package singleserver

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpgradeInstallCommand(t *testing.T) {
	got := upgradeInstallCommand("stable", false)
	want := "curl -fsSL https://singleserver.com/install.sh | SINGLESERVER_CHANNEL=stable SINGLESERVER_INSTALL_SKIP_FIRST_RUN=1 sh"
	if got != want {
		t.Fatalf("upgradeInstallCommand(stable, false) = %q, want %q", got, want)
	}

	got = upgradeInstallCommand("edge", true)
	want = "curl -fsSL https://singleserver.com/install.sh | SINGLESERVER_CHANNEL=edge SINGLESERVER_INSTALL_SKIP_FIRST_RUN=1 SINGLESERVER_SKIP_TAILSCALE=1 sh"
	if got != want {
		t.Fatalf("upgradeInstallCommand(edge, true) = %q, want %q", got, want)
	}
}

func TestUpgradeShouldSkipTailscale(t *testing.T) {
	cases := []struct {
		name              string
		envSkip           string
		envExternal       string
		serviceEnv        string
		tailscaleErr      error
		wantSkipTailscale bool
	}{
		{
			name:              "tailscale installed and normal mode",
			wantSkipTailscale: false,
		},
		{
			name:              "tailscale not installed",
			tailscaleErr:      os.ErrNotExist,
			wantSkipTailscale: true,
		},
		{
			name:              "external triggers in env",
			envExternal:       "1",
			wantSkipTailscale: true,
		},
		{
			name:              "external triggers in service env",
			serviceEnv:        "SINGLESERVER_EXTERNAL_TRIGGERS='1'\n",
			wantSkipTailscale: true,
		},
		{
			name:              "skip tailscale in env",
			envSkip:           "true",
			wantSkipTailscale: true,
		},
		{
			name:              "skip tailscale in service env",
			serviceEnv:        "SINGLESERVER_SKIP_TAILSCALE='1'\n",
			wantSkipTailscale: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("SINGLESERVER_STATE_DIR", dir)
			t.Setenv("SINGLESERVER_SKIP_TAILSCALE", tc.envSkip)
			t.Setenv("SINGLESERVER_EXTERNAL_TRIGGERS", tc.envExternal)
			if tc.serviceEnv != "" {
				if err := os.WriteFile(filepath.Join(dir, "singleserver.env"), []byte(tc.serviceEnv), 0600); err != nil {
					t.Fatal(err)
				}
			}

			origOutput := commandOutputFunc
			t.Cleanup(func() { commandOutputFunc = origOutput })
			commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
				if name == "tailscale" {
					if tc.tailscaleErr != nil {
						return "", tc.tailscaleErr
					}
					return "1.80.0", nil
				}
				return "", errors.New("unexpected command: " + name)
			}

			if got := upgradeShouldSkipTailscale(); got != tc.wantSkipTailscale {
				t.Fatalf("upgradeShouldSkipTailscale() = %v, want %v", got, tc.wantSkipTailscale)
			}
		})
	}
}

func TestCLIUpgradeNonInteractivePassesSkipFlags(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	t.Setenv("SINGLESERVER_EXTERNAL_TRIGGERS", "1")
	t.Setenv("SINGLESERVER_SKIP_TAILSCALE", "")

	origOutput := commandOutputFunc
	origRun := commandRunFunc
	t.Cleanup(func() {
		commandOutputFunc = origOutput
		commandRunFunc = origRun
	})
	commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
		return "", os.ErrNotExist
	}

	var ranCommands []string
	stopErr := errors.New("stop after restart")
	commandRunFunc = func(timeout time.Duration, name string, args ...string) error {
		ranCommands = append(ranCommands, name+" "+strings.Join(args, " "))
		if name == "systemctl" {
			return stopErr
		}
		return nil
	}

	var out bytes.Buffer
	err := cliUpgrade([]string{"--non-interactive"}, &out)
	if !errors.Is(err, stopErr) {
		t.Fatalf("expected stopErr, got %v", err)
	}
	if len(ranCommands) != 2 {
		t.Fatalf("expected 2 commands, got %#v", ranCommands)
	}
	if !strings.Contains(ranCommands[0], "SINGLESERVER_INSTALL_SKIP_FIRST_RUN=1") {
		t.Fatalf("installer command missing SINGLESERVER_INSTALL_SKIP_FIRST_RUN=1: %q", ranCommands[0])
	}
	if !strings.Contains(ranCommands[0], "SINGLESERVER_SKIP_TAILSCALE=1") {
		t.Fatalf("installer command missing SINGLESERVER_SKIP_TAILSCALE=1: %q", ranCommands[0])
	}
}
