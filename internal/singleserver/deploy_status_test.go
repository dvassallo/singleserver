package singleserver

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newTestGitHubClient(t *testing.T, rt roundTripFunc) *GitHubClient {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(filepath.Join(dir, "github.private-key.pem"), pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "github.json"), []byte(`{"app_id":1,"webhook_secret":"s"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	client := NewGitHubClient(dir)
	client.httpClient.Transport = rt
	return client
}

func TestReportStatusRefreshesExpiredToken(t *testing.T) {
	var statusAuth string
	client := newTestGitHubClient(t, func(r *http.Request) (*http.Response, error) {
		body := `{}`
		switch r.URL.Path {
		case "/app/installations/7/access_tokens":
			fresh, err := json.Marshal(InstallationToken{Token: "fresh", ExpiresAt: time.Now().Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			body = string(fresh)
		case "/repos/o/r/statuses/abc":
			statusAuth = r.Header.Get("Authorization")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewBufferString(body)), Header: http.Header{}}, nil
	})
	// The token the deploy started with expired while it ran.
	client.tokenCache[7] = InstallationToken{Token: "stale", ExpiresAt: time.Now().Add(-time.Minute)}

	m := NewDeployManager(log.New(io.Discard, "", 0), client)
	m.reportStatus(DeployRequest{Repo: "o/r", SHA: "abc", InstallationID: 7, Token: "stale", RunID: "t"}, "success", "done", nil)

	if statusAuth != "Bearer fresh" {
		t.Fatalf("status posted with %q, want a refreshed token", statusAuth)
	}
}

func TestReportStatusUsesExternalTokenWithoutInstallationID(t *testing.T) {
	var statusAuth string
	var tokenRequests int
	client := newTestGitHubClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/repos/o/r/statuses/abc":
			statusAuth = r.Header.Get("Authorization")
		default:
			tokenRequests++
		}
		return &http.Response{StatusCode: 201, Body: io.NopCloser(bytes.NewBufferString(`{}`)), Header: http.Header{}}, nil
	})

	var logs bytes.Buffer
	m := NewDeployManager(log.New(&logs, "", 0), client)
	m.reportStatus(DeployRequest{Repo: "o/r", SHA: "abc", Token: "external-token", RunID: "ext"}, "success", "done", nil)

	if statusAuth != "Bearer external-token" {
		t.Fatalf("status posted with %q, want external token", statusAuth)
	}
	if tokenRequests != 0 {
		t.Fatalf("expected no installation token requests, got %d", tokenRequests)
	}
	if logs.Len() != 0 {
		t.Fatalf("expected no error logs, got %q", logs.String())
	}
}

func TestReportStatusLogsFailureToRunLog(t *testing.T) {
	client := newTestGitHubClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/app/installations/7/access_tokens" {
			fresh, _ := json.Marshal(InstallationToken{Token: "fresh", ExpiresAt: time.Now().Add(time.Hour)})
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewBuffer(fresh)), Header: http.Header{}}, nil
		}
		return &http.Response{
			StatusCode: 401,
			Body:       io.NopCloser(bytes.NewBufferString(`{"message":"Bad credentials"}`)),
			Header:     http.Header{},
		}, nil
	})

	var baseLogs bytes.Buffer
	t.Setenv("SINGLESERVER_STATE_DIR", t.TempDir())
	runLog := newDeployRunLogger(log.New(&baseLogs, "", 0), "demo")
	defer runLog.Close()

	m := NewDeployManager(log.New(&baseLogs, "", 0), client)
	m.reportStatus(DeployRequest{Repo: "o/r", SHA: "abc", InstallationID: 7, RunID: "demo-1"}, "failure", "failed", runLog.Printf)

	want := "[deploy:demo-1] could not report failure status to GitHub:"
	if !strings.Contains(baseLogs.String(), want) {
		t.Fatalf("expected %q in base logs, got %q", want, baseLogs.String())
	}
	lines, ok, err := readAppDeployLogLines("demo", 10)
	if err != nil || !ok {
		t.Fatalf("expected per-app deploy log line, ok=%v err=%v", ok, err)
	}
	if !strings.Contains(strings.Join(lines, "\n"), want) {
		t.Fatalf("expected %q in per-app deploy log, got %v", want, lines)
	}
}
