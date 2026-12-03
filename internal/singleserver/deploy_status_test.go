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
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReportStatusRefreshesExpiredToken(t *testing.T) {
	dir := t.TempDir()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	os.WriteFile(filepath.Join(dir, "github.private-key.pem"), pemBytes, 0o600)
	os.WriteFile(filepath.Join(dir, "github.json"), []byte(`{"app_id":1,"webhook_secret":"s"}`), 0o600)

	var statusAuth string
	client := NewGitHubClient(dir)
	client.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{}`
		switch r.URL.Path {
		case "/app/installations/7/access_tokens":
			fresh, _ := json.Marshal(InstallationToken{Token: "fresh", ExpiresAt: time.Now().Add(time.Hour)})
			body = string(fresh)
		case "/repos/o/r/statuses/abc":
			statusAuth = r.Header.Get("Authorization")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewBufferString(body)), Header: http.Header{}}, nil
	})
	// The token the deploy started with expired while it ran.
	client.tokenCache[7] = InstallationToken{Token: "stale", ExpiresAt: time.Now().Add(-time.Minute)}

	m := NewDeployManager(log.New(io.Discard, "", 0), client)
	m.reportStatus(DeployRequest{Repo: "o/r", SHA: "abc", InstallationID: 7, RunID: "t"}, "success", "done")

	if statusAuth != "Bearer fresh" {
		t.Fatalf("status posted with %q, want a refreshed token", statusAuth)
	}
}
