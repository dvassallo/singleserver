package singleserver

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExternalGitHubTokenAuthForRepo(t *testing.T) {
	t.Setenv("SINGLESERVER_DEPLOY_TOKEN", "ghs_external_test_token")
	client := NewGitHubClient(t.TempDir())
	if !client.HasExternalToken() {
		t.Fatal("expected HasExternalToken() to be true")
	}
	installationID, token, err := client.AuthForRepo("owner/repo")
	if err != nil {
		t.Fatalf("AuthForRepo failed: %v", err)
	}
	if installationID != 0 {
		t.Fatalf("expected installationID 0, got %d", installationID)
	}
	if token != "ghs_external_test_token" {
		t.Fatalf("unexpected token: %q", token)
	}
}

func TestDoctorSkipsTailscaleAndGitHubInExternalTriggersMode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	t.Setenv("SINGLESERVER_EXTERNAL_TRIGGERS", "1")

	originalOutput := commandOutputFunc
	t.Cleanup(func() { commandOutputFunc = originalOutput })
	commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
		return "", os.ErrNotExist
	}

	var tsOut bytes.Buffer
	if !doctorTailscale(&tsOut, 2, false) {
		t.Fatalf("expected doctorTailscale to succeed in external triggers mode, got:\n%s", tsOut.String())
	}
	if !strings.Contains(tsOut.String(), "tailscale\tsetup\tskipped\t-\texternal triggers enabled") {
		t.Fatalf("unexpected tailscale output:\n%s", tsOut.String())
	}

	var ghOut bytes.Buffer
	gh := NewGitHubClient(dir)
	if !doctorGitHubSetup(&ghOut, gh, 2, "") {
		t.Fatalf("expected doctorGitHubSetup to succeed in external triggers mode, got:\n%s", ghOut.String())
	}
	if !strings.Contains(ghOut.String(), "github\tsetup\tskipped\t-\texternal triggers enabled") {
		t.Fatalf("unexpected github setup output:\n%s", ghOut.String())
	}

	var ghInstOut bytes.Buffer
	if !doctorGitHubInstallation(&ghInstOut, gh, AppConfig{Name: "api", Repo: "acme/api"}) {
		t.Fatalf("expected doctorGitHubInstallation to succeed in external triggers mode, got:\n%s", ghInstOut.String())
	}
	if !strings.Contains(ghInstOut.String(), "api\tgithub_installation\tskipped\t-\texternal triggers enabled") {
		t.Fatalf("unexpected github installation output:\n%s", ghInstOut.String())
	}
}

func TestEnvListJSONAndKeysOnly(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "apps.yml")
	t.Setenv("SINGLESERVER_CONFIG", configPath)
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	if err := os.WriteFile(configPath, []byte("apps:\n  - acme/api\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeAppEnv("api", map[string]string{
		"APP_ENV":      "production",
		"DATABASE_URL": "sqlite:///storage/app.db",
	}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	out := newJSONOutput(&buf)
	if err := cliEnv([]string{"list", "api"}, out); err != nil {
		t.Fatal(err)
	}
	if err := out.Flush(); err != nil {
		t.Fatal(err)
	}
	var full struct {
		App  string       `json:"app"`
		Vars []EnvVarView `json:"vars"`
	}
	if err := json.Unmarshal(buf.Bytes(), &full); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, buf.String())
	}
	if full.App != "api" || len(full.Vars) != 2 || full.Vars[0].Key != "APP_ENV" || full.Vars[0].Value != "production" {
		t.Fatalf("unexpected env list json: %+v", full)
	}

	buf.Reset()
	outKeys := newJSONOutput(&buf)
	if err := cliEnv([]string{"list", "api", "--keys-only"}, outKeys); err != nil {
		t.Fatal(err)
	}
	if err := outKeys.Flush(); err != nil {
		t.Fatal(err)
	}
	var keysOnly struct {
		App  string       `json:"app"`
		Vars []EnvVarView `json:"vars"`
	}
	if err := json.Unmarshal(buf.Bytes(), &keysOnly); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, buf.String())
	}
	if len(keysOnly.Vars) != 2 || keysOnly.Vars[1].Key != "DATABASE_URL" || keysOnly.Vars[1].Value != "" {
		t.Fatalf("expected keys-only to omit values: %+v", keysOnly)
	}
}

func TestDomainsListJSON(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "apps.yml")
	t.Setenv("SINGLESERVER_CONFIG", configPath)
	if err := os.WriteFile(configPath, []byte(`apps:
  - repo: acme/api
    hosts:
      - api.example.com
      - www.example.com
  - repo: acme/worker
`), 0600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	out := newJSONOutput(&buf)
	if err := cliDomains([]string{"list"}, out, log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	if err := out.Flush(); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Domains []DomainView `json:"domains"`
	}
	if err := json.Unmarshal(buf.Bytes(), &payload); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, buf.String())
	}
	if len(payload.Domains) != 2 || payload.Domains[0].Host != "api.example.com" || payload.Domains[1].Host != "www.example.com" {
		t.Fatalf("unexpected domains json: %+v", payload)
	}
}

func TestDomainsListJSONQualifiesPrivateHosts(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "apps.yml")
	t.Setenv("SINGLESERVER_CONFIG", configPath)
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	if err := writeTailscaleState(&TailscaleState{Hostname: "box.corp.ts.net"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(`apps:
  - repo: acme/api
    hosts:
      - api.example.com
  - repo: acme/internal
    tunnel: private
    hosts:
      - internal
`), 0600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	out := newJSONOutput(&buf)
	if err := cliDomains([]string{"list"}, out, log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	if err := out.Flush(); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Domains []DomainView `json:"domains"`
	}
	if err := json.Unmarshal(buf.Bytes(), &payload); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, buf.String())
	}
	if len(payload.Domains) != 2 || payload.Domains[0].Host != "api.example.com" || payload.Domains[1].Host != "internal.corp.ts.net" {
		t.Fatalf("unexpected domains json: %+v", payload)
	}
}

func TestBackupsListJSONAndText(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "apps.yml")
	backupDir := filepath.Join(dir, "backups")
	t.Setenv("SINGLESERVER_CONFIG", configPath)
	t.Setenv("SINGLESERVER_BACKUP_DIR", backupDir)
	if err := os.WriteFile(configPath, []byte("apps:\n  - acme/api\n"), 0600); err != nil {
		t.Fatal(err)
	}
	appBackupDir := filepath.Join(backupDir, "api")
	if err := os.MkdirAll(appBackupDir, 0700); err != nil {
		t.Fatal(err)
	}
	older := filepath.Join(appBackupDir, "20260601T000000Z.tar.gz")
	newer := filepath.Join(appBackupDir, "20260602T000000Z.tar.gz")
	if err := os.WriteFile(older, []byte("old-archive"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newer, []byte("new-archive-data"), 0600); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	_ = os.Chtimes(older, t1, t1)
	_ = os.Chtimes(newer, t2, t2)

	var buf bytes.Buffer
	out := newJSONOutput(&buf)
	if err := cliBackups([]string{"api"}, out); err != nil {
		t.Fatal(err)
	}
	if err := out.Flush(); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Backups []BackupView `json:"backups"`
	}
	if err := json.Unmarshal(buf.Bytes(), &payload); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, buf.String())
	}
	if len(payload.Backups) != 2 {
		t.Fatalf("expected 2 backups, got %+v", payload)
	}
	if payload.Backups[0].ID != "20260602T000000Z" || payload.Backups[0].SizeBytes != int64(len("new-archive-data")) {
		t.Fatalf("expected newest backup first: %+v", payload.Backups[0])
	}
	if payload.Backups[1].ID != "20260601T000000Z" {
		t.Fatalf("expected older backup second: %+v", payload.Backups[1])
	}
}

func TestAcquireAppDeployLockSerializesAccess(t *testing.T) {
	t.Setenv("SINGLESERVER_STATE_DIR", t.TempDir())
	unlock1, err := acquireAppDeployLock("api")
	if err != nil {
		t.Fatalf("first lock failed: %v", err)
	}
	acquiredSecond := make(chan struct{})
	go func() {
		unlock2, err := acquireAppDeployLock("api")
		if err != nil {
			t.Errorf("second lock failed: %v", err)
			return
		}
		close(acquiredSecond)
		unlock2()
	}()

	select {
	case <-acquiredSecond:
		t.Fatal("second lock should block while first lock is held")
	case <-time.After(50 * time.Millisecond):
	}

	unlock1()

	select {
	case <-acquiredSecond:
	case <-time.After(2 * time.Second):
		t.Fatal("second lock did not acquire after first lock released")
	}
}
