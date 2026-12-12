package singleserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func withFakeTailscaleAPI(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	original := tailscaleAPIBaseURL
	tailscaleAPIBaseURL = server.URL
	t.Cleanup(func() {
		tailscaleAPIBaseURL = original
		server.Close()
	})
}

func TestTailscaleAPIToken(t *testing.T) {
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/oauth/token" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil || r.PostForm.Get("client_id") != "id" || r.PostForm.Get("client_secret") != "secret" {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
	})

	token, err := tailscaleAPIToken("id", "secret")
	if err != nil || token != "tok" {
		t.Fatalf("expected token, got %q, %v", token, err)
	}
	if _, err := tailscaleAPIToken("id", "wrong"); err == nil {
		t.Fatal("expected error for bad credentials")
	}
}

func TestEnsureVIPServicePreservesAddrs(t *testing.T) {
	var putBody vipService
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(vipService{Name: "svc:app", Addrs: []string{"100.99.0.1"}, Tags: []string{tailscaleServiceTag}})
		case http.MethodPut:
			if err := json.NewDecoder(r.Body).Decode(&putBody); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	})

	created, err := ensureVIPService("tok", "app", "Single Server app app")
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("adopting an existing service is not creating one")
	}
	if putBody.Name != "svc:app" || len(putBody.Addrs) != 1 || putBody.Addrs[0] != "100.99.0.1" {
		t.Fatalf("expected existing addrs preserved, got %+v", putBody)
	}
	if len(putBody.Tags) != 1 || putBody.Tags[0] != tailscaleServiceTag {
		t.Fatalf("expected service tagged %s, got %+v", tailscaleServiceTag, putBody.Tags)
	}
	if len(putBody.Ports) != 1 || putBody.Ports[0] != "tcp:443" {
		t.Fatalf("expected tcp:443 port, got %+v", putBody.Ports)
	}
}

func TestEnsureVIPServiceCreatesWhenMissing(t *testing.T) {
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			http.NotFound(w, r)
		case http.MethodPut:
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	})

	created, err := ensureVIPService("tok", "app", "Single Server app app")
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("a service made from a 404 was created")
	}
}

func TestEnsureVIPServiceRefusesForeignService(t *testing.T) {
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			t.Fatal("a foreign service must not be overwritten")
		}
		_ = json.NewEncoder(w).Encode(vipService{Name: "svc:app", Tags: []string{"tag:other"}})
	})

	_, err := ensureVIPService("tok", "app", "Single Server app app")
	if err == nil || !strings.Contains(err.Error(), "not created by Single Server") {
		t.Fatalf("expected a foreign-service error, got: %v", err)
	}
}

func TestEnsureVIPServiceFailsOnTransientGetError(t *testing.T) {
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			t.Fatal("a PUT after a failed GET could drop the service's addrs")
		}
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	})

	_, err := ensureVIPService("tok", "app", "Single Server app app")
	if err == nil || !strings.Contains(err.Error(), "HTTP 429") {
		t.Fatalf("expected the GET failure surfaced, got: %v", err)
	}
}

func TestDeleteVIPServiceTolerates404(t *testing.T) {
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	if err := deleteVIPService("tok", "gone"); err != nil {
		t.Fatal(err)
	}
}

func TestPromptTailscaleOAuthClient(t *testing.T) {
	origInteractive := addPromptInteractiveFunc
	origInput := addPromptInput
	t.Cleanup(func() {
		addPromptInteractiveFunc = origInteractive
		addPromptInput = origInput
	})

	addPromptInteractiveFunc = func() bool { return false }
	if id, secret, err := promptTailscaleOAuthClient(&bytes.Buffer{}); err != nil || id != "" || secret != "" {
		t.Fatalf("expected silent skip when not interactive, got %q/%q, %v", id, secret, err)
	}

	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("client_secret") != "good" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
	})

	addPromptInteractiveFunc = func() bool { return true }
	addPromptInput = strings.NewReader("my-id\nbad\nmy-id\ngood\n")
	var out bytes.Buffer
	id, secret, err := promptTailscaleOAuthClient(&out)
	if err != nil {
		t.Fatal(err)
	}
	if id != "my-id" || secret != "good" {
		t.Fatalf("expected validated credentials after retry, got %q/%q", id, secret)
	}
	for _, want := range []string{"autoApprovers", "Trust credentials", "didn't work"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected output to contain %q:\n%s", want, out.String())
		}
	}

	addPromptInput = strings.NewReader("\n")
	if id, _, err := promptTailscaleOAuthClient(&bytes.Buffer{}); err != nil || id != "" {
		t.Fatalf("expected empty on skip, got %q, %v", id, err)
	}
}

func TestTailscaleServiceNameDerivation(t *testing.T) {
	cases := []struct {
		name string
		app  AppConfig
		want string
	}{
		{"first label of the domain", AppConfig{Name: "scoreboard", Hosts: []string{"scores.corp.ts.net"}}, "scores"},
		{"bare label domain", AppConfig{Name: "scoreboard", Hosts: []string{"scores"}}, "scores"},
		{"app name without a domain", AppConfig{Name: "scoreboard"}, "scoreboard"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tailscaleServiceName(tc.app); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTailscaleServiceNameForHostFollowsTheHostBeingSynced(t *testing.T) {
	if got := tailscaleServiceNameForHost("scores.corp.ts.net", "scoreboard"); got != "scores" {
		t.Fatalf("got %q, want %q", got, "scores")
	}
	if got := tailscaleServiceNameForHost("", "scoreboard"); got != "scoreboard" {
		t.Fatalf("got %q, want %q", got, "scoreboard")
	}
}

func stubTailscaleServeCommands(t *testing.T, failOn ...string) *[][]string {
	t.Helper()
	original := commandRunFunc
	t.Cleanup(func() { commandRunFunc = original })
	calls := &[][]string{}
	commandRunFunc = func(timeout time.Duration, name string, args ...string) error {
		if name != "tailscale" {
			return nil
		}
		*calls = append(*calls, args)
		joined := strings.Join(args, " ")
		for _, fail := range failOn {
			if strings.Contains(joined, fail) {
				return fmt.Errorf("tailscale %s: exit status 1", joined)
			}
		}
		return nil
	}
	return calls
}

func TestUnserveTailscaleServiceReportsFailureToStopServing(t *testing.T) {
	calls := stubTailscaleServeCommands(t, "off")

	var out bytes.Buffer
	err := unserveTailscaleService("scoreboard", "scores", &out)
	if err == nil {
		t.Fatal("expected an error when `tailscale serve ... off` fails")
	}
	for _, want := range []string{"svc:scores", "may still serve it"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected error to mention %q, got: %v", want, err)
		}
	}
	if len(*calls) != 2 {
		t.Fatalf("expected drain then off, got %+v", *calls)
	}
}

func TestUnserveTailscaleServiceToleratesDrainFailure(t *testing.T) {
	calls := stubTailscaleServeCommands(t, "drain")

	var out bytes.Buffer
	if err := unserveTailscaleService("scoreboard", "scores", &out); err != nil {
		t.Fatalf("expected a failed drain to be tolerated, got: %v", err)
	}
	if len(*calls) != 2 {
		t.Fatalf("expected off to run after a failed drain, got %+v", *calls)
	}
	if joined := strings.Join((*calls)[1], " "); !strings.Contains(joined, "off") {
		t.Fatalf("expected the second call to turn the service off, got %q", joined)
	}
}

func TestSyncTailscaleAppDomainRemovalFailsWhenServiceKeepsServing(t *testing.T) {
	t.Setenv("SINGLESERVER_STATE_DIR", t.TempDir())
	t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "")
	t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "")
	stubTailscaleServeCommands(t, "off")

	app := AppConfig{Name: "scoreboard", Hosts: []string{"scores.corp.ts.net"}, Tunnel: "private"}
	var out bytes.Buffer
	err := syncTailscaleAppDomain(app, "scores.corp.ts.net", false, &out)
	if err == nil {
		t.Fatalf("expected removal to fail when the service keeps serving, output:\n%s", out.String())
	}
	if !strings.Contains(err.Error(), "svc:scores") {
		t.Fatalf("expected the error to name the service, got: %v", err)
	}
}

func TestWriteTailscaleStateEnforces0600Permissions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	path := filepath.Join(dir, "tailscale.json")
	if err := os.WriteFile(path, []byte(`{"hostname":"box.corp.ts.net"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}

	if err := writeTailscaleState(&TailscaleState{
		Hostname:          "box.corp.ts.net",
		OAuthClientID:     "cid",
		OAuthClientSecret: "super-secret",
	}); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0600 {
		t.Fatalf("tailscale.json permissions = %#o, want 0600", stat.Mode().Perm())
	}
}

func TestTailscaleAPITokenRedactsSecretInErrors(t *testing.T) {
	secret := "tskey-client-topsecret-value"
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rejected secret "+secret, http.StatusUnauthorized)
	})

	_, err := tailscaleAPIToken("cid", secret)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked client secret: %v", err)
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected redacted marker, got: %v", err)
	}
}

func TestTailscaleConnectStoresOAuthFromEnvAndStdin(t *testing.T) {
	cases := []struct {
		name      string
		envID     string
		envSecret string
		stdin     string
		args      []string
	}{
		{
			name:      "env vars without argv flags",
			envID:     "env-client-id",
			envSecret: "env-client-secret",
		},
		{
			name:  "secret from stdin",
			stdin: "stdin-client-secret\n",
			args:  []string{"--oauth-client-id", "stdin-client-id", "--oauth-client-secret-stdin"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("SINGLESERVER_STATE_DIR", dir)
			t.Setenv("SINGLESERVER_CONFIG", filepath.Join(dir, "apps.yml"))
			t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", tc.envID)
			t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", tc.envSecret)
			setBaseDirsForTest(t, dir)

			wantID := tc.envID
			wantSecret := tc.envSecret
			if tc.stdin != "" {
				wantID = "stdin-client-id"
				wantSecret = "stdin-client-secret"
			}

			withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil || r.PostForm.Get("client_id") != wantID || r.PostForm.Get("client_secret") != wantSecret {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
			})

			origOut := commandOutputFunc
			origRun := commandRunFunc
			origRunW := commandRunToWriterFunc
			origReady := tailscaleFunnelReadyFunc
			origInteractive := addPromptInteractiveFunc
			origStdin := tailscaleOAuthStdin
			t.Cleanup(func() {
				commandOutputFunc = origOut
				commandRunFunc = origRun
				commandRunToWriterFunc = origRunW
				tailscaleFunnelReadyFunc = origReady
				addPromptInteractiveFunc = origInteractive
				tailscaleOAuthStdin = origStdin
			})
			addPromptInteractiveFunc = func() bool { return false }
			tailscaleOAuthStdin = strings.NewReader(tc.stdin)
			commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
				switch strings.Join(args, " ") {
				case "version":
					return "1.84.0", nil
				case "status --json":
					return `{"BackendState":"Running","Self":{"DNSName":"box.corp.ts.net.","HostName":"box","Tags":["tag:singleserver"]}}`, nil
				default:
					return "", fmt.Errorf("unexpected: %s %v", name, args)
				}
			}
			commandRunFunc = func(timeout time.Duration, name string, args ...string) error { return nil }
			commandRunToWriterFunc = func(w io.Writer, timeout time.Duration, name string, args ...string) error { return nil }
			tailscaleFunnelReadyFunc = func(funnelURL string, timeout time.Duration) error { return nil }

			var out bytes.Buffer
			if err := cliTailscaleConnect(tc.args, &out); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), wantSecret) {
				t.Fatalf("connect output leaked OAuth secret:\n%s", out.String())
			}

			state, err := loadTailscaleState()
			if err != nil {
				t.Fatal(err)
			}
			if state.OAuthClientID != wantID || state.OAuthClientSecret != wantSecret {
				t.Fatalf("stored OAuth credentials = %q/%q, want %q/%q", state.OAuthClientID, state.OAuthClientSecret, wantID, wantSecret)
			}
			stat, err := os.Stat(filepath.Join(dir, "tailscale.json"))
			if err != nil {
				t.Fatal(err)
			}
			if stat.Mode().Perm() != 0600 {
				t.Fatalf("tailscale.json perms = %#o, want 0600", stat.Mode().Perm())
			}
		})
	}
}

func TestTailscaleConnectRejectsConflictingOrIncompleteOAuthAndMissingBinary(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	t.Setenv("SINGLESERVER_CONFIG", filepath.Join(dir, "apps.yml"))
	t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "")
	t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "")
	setBaseDirsForTest(t, dir)

	var out bytes.Buffer
	if err := cliTailscaleConnect([]string{"--oauth-client-id", "id", "--oauth-client-secret", "sec", "--oauth-client-secret-stdin"}, &out); err == nil || !strings.Contains(err.Error(), "cannot combine") {
		t.Fatalf("expected conflicting flags error, got %v", err)
	}
	if err := cliTailscaleConnect([]string{"--oauth-client-id", "id"}, &out); err == nil || !strings.Contains(err.Error(), "together") {
		t.Fatalf("expected paired credential error, got %v", err)
	}

	origOut := commandOutputFunc
	t.Cleanup(func() { commandOutputFunc = origOut })
	commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
		return "", os.ErrNotExist
	}
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not validate or store OAuth credentials when tailscale is not installed")
	})

	t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "id")
	t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "sec")
	if err := cliTailscaleConnect(nil, &out); err == nil || !strings.Contains(err.Error(), "tailscale is not installed") {
		t.Fatalf("expected missing tailscale error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tailscale.json")); !os.IsNotExist(err) {
		t.Fatalf("tailscale.json should not have been created when tailscale is missing, err=%v", err)
	}
}

func TestDeleteVIPServiceRefusesForeignService(t *testing.T) {
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(vipService{Name: "svc:foreign", Tags: []string{"tag:other"}})
		case http.MethodDelete:
			t.Fatal("must not delete a foreign Tailscale service")
		default:
			http.NotFound(w, r)
		}
	})

	err := deleteVIPService("tok", "foreign")
	if err == nil || !strings.Contains(err.Error(), "not created by Single Server") {
		t.Fatalf("expected foreign-service refusal, got: %v", err)
	}
}

func TestDeleteVIPServiceDeletesSingleServerOwnedService(t *testing.T) {
	deleted := false
	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(vipService{Name: "svc:app", Tags: []string{tailscaleServiceTag}})
		case http.MethodDelete:
			deleted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})

	if err := deleteVIPService("tok", "app"); err != nil {
		t.Fatal(err)
	}
	if !deleted {
		t.Fatal("expected DELETE request for Single Server-owned service")
	}
}

func TestSyncTailscaleAppDomainRollbackBehaviorOnServeFailure(t *testing.T) {
	t.Run("surfaces rollback delete error when newly created", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("SINGLESERVER_STATE_DIR", dir)
		t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "cid")
		t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "csec")
		if err := writeTailscaleState(&TailscaleState{Hostname: "box.corp.ts.net"}); err != nil {
			t.Fatal(err)
		}
		withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
		})

		origEnsure := ensureVIPServiceFunc
		origDelete := deleteVIPServiceFunc
		origOut := commandOutputFunc
		t.Cleanup(func() {
			ensureVIPServiceFunc = origEnsure
			deleteVIPServiceFunc = origDelete
			commandOutputFunc = origOut
		})
		ensureVIPServiceFunc = func(token, name, comment string) (bool, error) { return true, nil }
		deleteVIPServiceFunc = func(token, name string) error { return fmt.Errorf("api down") }
		commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
			return `{"BackendState":"Running","Self":{"DNSName":"box.corp.ts.net.","Tags":["tag:singleserver"]}}`, nil
		}
		stubTailscaleServeCommands(t, "serve")

		app := AppConfig{Name: "scoreboard", Tunnel: TunnelPrivate, Hosts: []string{"scoreboard"}}
		err := syncTailscaleAppDomain(app, "scoreboard", true, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "failed to serve svc:scoreboard") || !strings.Contains(err.Error(), "rollback deletion of svc:scoreboard failed: api down") {
			t.Fatalf("expected both serve and rollback errors surfaced, got: %v", err)
		}
	})

	t.Run("does not delete pre-existing service when serve fails", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("SINGLESERVER_STATE_DIR", dir)
		t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "cid")
		t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "csec")
		if err := writeTailscaleState(&TailscaleState{Hostname: "box.corp.ts.net"}); err != nil {
			t.Fatal(err)
		}
		withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
		})

		origEnsure := ensureVIPServiceFunc
		origDelete := deleteVIPServiceFunc
		origOut := commandOutputFunc
		t.Cleanup(func() {
			ensureVIPServiceFunc = origEnsure
			deleteVIPServiceFunc = origDelete
			commandOutputFunc = origOut
		})
		ensureVIPServiceFunc = func(token, name, comment string) (bool, error) { return false, nil }
		deleteVIPServiceFunc = func(token, name string) error {
			t.Fatal("must not delete pre-existing service on serve failure")
			return nil
		}
		commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
			return `{"BackendState":"Running","Self":{"DNSName":"box.corp.ts.net.","Tags":["tag:singleserver"]}}`, nil
		}
		stubTailscaleServeCommands(t, "serve")

		app := AppConfig{Name: "scoreboard", Tunnel: TunnelPrivate, Hosts: []string{"scoreboard"}}
		err := syncTailscaleAppDomain(app, "scoreboard", true, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "failed to serve svc:scoreboard") {
			t.Fatalf("expected serve error, got: %v", err)
		}
	})
}

func TestPrivateAppsFailFastWithoutTailscale(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "cid")
	t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "csec")

	origOut := commandOutputFunc
	origInteractive := addPromptInteractiveFunc
	origEnsure := ensureVIPServiceFunc
	t.Cleanup(func() {
		commandOutputFunc = origOut
		addPromptInteractiveFunc = origInteractive
		ensureVIPServiceFunc = origEnsure
	})
	addPromptInteractiveFunc = func() bool { return true }
	ensureVIPServiceFunc = func(token, name, comment string) (bool, error) {
		t.Fatal("must not call Tailscale API when tailscale is not installed or running")
		return false, nil
	}

	t.Run("tailscale not installed (SINGLESERVER_SKIP_TAILSCALE)", func(t *testing.T) {
		commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
			return "", os.ErrNotExist
		}
		var out bytes.Buffer
		err := ensureTailscaleServicesReady(&out)
		if err == nil || !strings.Contains(err.Error(), "SINGLESERVER_SKIP_TAILSCALE") {
			t.Fatalf("expected missing Tailscale error, got: %v", err)
		}
		if out.Len() != 0 {
			t.Fatalf("should not prompt when Tailscale is missing, got:\n%s", out.String())
		}

		app := AppConfig{Name: "scoreboard", Tunnel: TunnelPrivate, Hosts: []string{"scores.corp.ts.net"}}
		err = syncTailscaleAppDomain(app, "scores.corp.ts.net", true, &out)
		if err == nil || !strings.Contains(err.Error(), "not installed") {
			t.Fatalf("expected sync to fail before API when Tailscale is missing, got: %v", err)
		}
	})

	t.Run("tailscale installed but stopped", func(t *testing.T) {
		commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
			if strings.Join(args, " ") == "version" {
				return "1.84.0", nil
			}
			return `{"BackendState":"Stopped"}`, nil
		}
		err := ensureTailscaleServicesReady(&bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "connected") {
			t.Fatalf("expected not-connected error, got: %v", err)
		}
	})
}

func TestTailscaleConnectSkipsFunnelInExternalTriggersMode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	t.Setenv("SINGLESERVER_CONFIG", filepath.Join(dir, "apps.yml"))
	t.Setenv("SINGLESERVER_EXTERNAL_TRIGGERS", "1")
	t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "cid")
	t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "csec")
	setBaseDirsForTest(t, dir)

	withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
	})

	origOut := commandOutputFunc
	origRun := commandRunFunc
	origRunW := commandRunToWriterFunc
	origInteractive := addPromptInteractiveFunc
	t.Cleanup(func() {
		commandOutputFunc = origOut
		commandRunFunc = origRun
		commandRunToWriterFunc = origRunW
		addPromptInteractiveFunc = origInteractive
	})
	addPromptInteractiveFunc = func() bool { return false }
	commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "version":
			return "1.84.0", nil
		case "status --json":
			return `{"BackendState":"Running","Self":{"DNSName":"box.corp.ts.net.","HostName":"box","Tags":["tag:singleserver"]}}`, nil
		default:
			return "", fmt.Errorf("unexpected: %s %v", name, args)
		}
	}
	commandRunFunc = func(timeout time.Duration, name string, args ...string) error { return nil }
	commandRunToWriterFunc = func(w io.Writer, timeout time.Duration, name string, args ...string) error {
		t.Fatalf("funnel must not run in external triggers mode: %s %v", name, args)
		return nil
	}

	var out bytes.Buffer
	if err := cliTailscaleConnect(nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "tailscale\tfunnel\tskipped\t-\texternal triggers enabled") {
		t.Fatalf("expected funnel skipped output, got:\n%s", out.String())
	}
	state, err := loadTailscaleState()
	if err != nil {
		t.Fatal(err)
	}
	if state.Hostname != "box.corp.ts.net" || state.OAuthClientID != "cid" || state.OAuthClientSecret != "csec" || state.FunnelURL != "" {
		t.Fatalf("unexpected tailscale state: %+v", state)
	}
}

func TestDoctorTailscaleWithPrivateAppsAndExternalTriggers(t *testing.T) {
	t.Run("external triggers with private apps requires running tagged tailscale and working oauth", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("SINGLESERVER_STATE_DIR", dir)
		t.Setenv("SINGLESERVER_EXTERNAL_TRIGGERS", "1")
		t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "")
		t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "")

		origOut := commandOutputFunc
		t.Cleanup(func() { commandOutputFunc = origOut })

		// Missing Tailscale fails when private apps exist.
		commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
			return "", os.ErrNotExist
		}
		var out bytes.Buffer
		if doctorTailscale(&out, 1, true) {
			t.Fatalf("expected doctorTailscale to fail without Tailscale when private apps exist:\n%s", out.String())
		}

		// Running but untagged and missing OAuth fails.
		commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
			if strings.Join(args, " ") == "version" {
				return "1.84.0", nil
			}
			return `{"BackendState":"Running","Self":{"DNSName":"box.corp.ts.net.","HostName":"box"}}`, nil
		}
		out.Reset()
		if doctorTailscale(&out, 1, true) {
			t.Fatalf("expected doctorTailscale to fail when untagged/missing OAuth:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "tailscale\ttags\tfailed") || !strings.Contains(out.String(), "tailscale\toauth\tfailed") {
			t.Fatalf("expected tags and oauth failure checks:\n%s", out.String())
		}

		// Running, tagged, working OAuth passes and skips Funnel.
		if err := writeTailscaleState(&TailscaleState{
			Hostname:          "box.corp.ts.net",
			OAuthClientID:     "cid",
			OAuthClientSecret: "csec",
		}); err != nil {
			t.Fatal(err)
		}
		withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
		})
		commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
			if strings.Join(args, " ") == "version" {
				return "1.84.0", nil
			}
			return `{"BackendState":"Running","Self":{"DNSName":"box.corp.ts.net.","HostName":"box","Tags":["tag:singleserver"]}}`, nil
		}
		out.Reset()
		if !doctorTailscale(&out, 1, true) {
			t.Fatalf("expected doctorTailscale to pass in external triggers mode with healthy private app setup:\n%s", out.String())
		}
		for _, want := range []string{"tailscale\toauth\tok", "tailscale\tfunnel\tskipped"} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("expected %q in output:\n%s", want, out.String())
			}
		}
	})

	t.Run("normal mode fails doctor when oauth fails for private apps", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("SINGLESERVER_STATE_DIR", dir)
		t.Setenv("SINGLESERVER_EXTERNAL_TRIGGERS", "")
		t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "cid")
		t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "bad")
		if err := writeTailscaleState(&TailscaleState{
			Hostname:  "box.corp.ts.net",
			FunnelURL: "https://box.corp.ts.net",
		}); err != nil {
			t.Fatal(err)
		}
		withFakeTailscaleAPI(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "invalid_client", http.StatusUnauthorized)
		})

		origOut := commandOutputFunc
		origRun := commandRunFunc
		t.Cleanup(func() {
			commandOutputFunc = origOut
			commandRunFunc = origRun
		})
		commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
			if strings.Join(args, " ") == "version" {
				return "1.84.0", nil
			}
			return `{"BackendState":"Running","Self":{"DNSName":"box.corp.ts.net.","HostName":"box","Tags":["tag:singleserver"]}}`, nil
		}
		commandRunFunc = func(timeout time.Duration, name string, args ...string) error { return nil }

		var out bytes.Buffer
		if doctorTailscale(&out, 1, true) {
			t.Fatalf("expected doctorTailscale to return false when OAuth fails:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "tailscale\toauth\tfailed") {
			t.Fatalf("expected oauth failure check:\n%s", out.String())
		}
	})
}

func TestDoctorCloudflareIgnoresPrivateAppsWhileCheckingPublicApps(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "cloudflared.yml")
	credentialsPath := filepath.Join(dir, "cloudflared.json")
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "cloudflare.json"), []byte(`{
  "api_token": "token",
  "account_id": "account",
  "tunnel_id": "tunnel",
  "credentials_file": "`+credentialsPath+`",
  "config_file": "`+configPath+`"
}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialsPath, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(`ingress:
  - hostname: app.example.com
    service: http://127.0.0.1:80
  - service: http_status:404
`), 0600); err != nil {
		t.Fatal(err)
	}

	stubCommandRun(t)
	origVerify := verifyCloudflareDNSRecordFunc
	t.Cleanup(func() { verifyCloudflareDNSRecordFunc = origVerify })
	var verified []string
	verifyCloudflareDNSRecordFunc = func(host string, state *CloudflareState, client *CloudflareClient) (string, error) {
		verified = append(verified, host)
		return state.TunnelID + ".cfargotunnel.com", nil
	}

	apps := []AppConfig{
		{Repo: "owner/pub", Name: "pub", Tunnel: TunnelPublic, Hosts: []string{"app.example.com"}},
		{Repo: "owner/priv", Name: "priv", Tunnel: TunnelPrivate, Hosts: []string{"priv.corp.ts.net"}},
	}
	var out bytes.Buffer
	if !doctorCloudflare(&out, apps, apps) {
		t.Fatalf("expected doctorCloudflare to pass for mixed public/private apps:\n%s", out.String())
	}
	if len(verified) != 1 || verified[0] != "app.example.com" {
		t.Fatalf("expected only public host verified by Cloudflare, got %v", verified)
	}
	if strings.Contains(out.String(), "priv.corp.ts.net") {
		t.Fatalf("private host should not appear in Cloudflare checks:\n%s", out.String())
	}
}
