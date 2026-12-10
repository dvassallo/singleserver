package singleserver

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestDeployScriptNeverEmbedsTokenInRemoteURL(t *testing.T) {
	if strings.Contains(kamalDeployScript, "x-access-token:${SINGLESERVER_GITHUB_TOKEN}") {
		t.Fatal("deploy_script.sh must not embed SINGLESERVER_GITHUB_TOKEN in a git remote URL")
	}
	if !strings.Contains(kamalDeployScript, "credential.https://github.com.helper=") {
		t.Fatal("deploy_script.sh must authenticate GitHub over git credential helper")
	}
}

func TestDeployScriptCleansLegacyTokenAndKeepsTokenOutOfGitConfigOnFailure(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	repoDir := filepath.Join(root, "repo")
	argvLog := filepath.Join(root, "git-argv.log")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create a real git repository with a legacy tokenized remote URL.
	if out, err := exec.Command("git", "init", repoDir).CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", repoDir, "remote", "add", "origin", "https://x-access-token:OLD_LEAKED_TOKEN@github.com/acme/web.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add failed: %v\n%s", err, out)
	}

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	fakeGit := `#!/bin/sh
printf '%s\n' "$*" >> "` + argvLog + `"
for arg in "$@"; do
  if [ "$arg" = "fetch" ]; then
    echo "simulated fetch crash" >&2
    exit 1
  fi
done
exec "` + realGit + `" "$@"
`
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte(fakeGit), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", "-c", kamalDeployScript)
	cmd.Env = append(os.Environ(),
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SINGLESERVER_APP_NAME=web",
		"SINGLESERVER_REPO_DIR="+repoDir,
		"SINGLESERVER_REPO=acme/web",
		"SINGLESERVER_SHA=deadbeef",
		"SINGLESERVER_GITHUB_TOKEN=NEW_SECRET_TOKEN",
		"SINGLESERVER_GENERATED_DEPLOY_YML=",
		"SINGLESERVER_GENERATED_DOCKERFILE=",
		"SINGLESERVER_GENERATED_DOCKERFILE_SOURCE=",
		"SINGLESERVER_ENV_FILE="+filepath.Join(root, "missing.env"),
	)
	if err := cmd.Run(); err == nil {
		t.Fatal("expected deploy script to fail on simulated fetch crash")
	}

	gitConfig, err := os.ReadFile(filepath.Join(repoDir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gitConfig), "OLD_LEAKED_TOKEN") || strings.Contains(string(gitConfig), "NEW_SECRET_TOKEN") {
		t.Fatalf(".git/config still contains a token:\n%s", gitConfig)
	}
	if !strings.Contains(string(gitConfig), "https://github.com/acme/web.git") {
		t.Fatalf("expected clean remote URL in .git/config:\n%s", gitConfig)
	}

	loggedArgs, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(loggedArgs), "NEW_SECRET_TOKEN") {
		t.Fatalf("git argv leaked token:\n%s", loggedArgs)
	}
}

func TestDeployScriptUnsetsTokenBeforeKamal(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	repoDir := filepath.Join(root, "repo")
	kamalEnvLog := filepath.Join(root, "kamal-token.txt")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if out, err := exec.Command("git", "init", repoDir).CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", repoDir, "remote", "add", "origin", "https://github.com/acme/web.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add failed: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	fakeGit := `#!/bin/sh
for arg in "$@"; do
  case "$arg" in
    fetch|reset|clean) exit 0 ;;
  esac
done
exec "` + realGit + `" "$@"
`
	fakeDocker := "#!/bin/sh\nexit 0\n"
	fakeKamal := `#!/bin/sh
printf '%s' "${SINGLESERVER_GITHUB_TOKEN:-UNSET}" > "` + kamalEnvLog + `"
exit 0
`
	for name, body := range map[string]string{
		"git":    fakeGit,
		"docker": fakeDocker,
		"kamal":  fakeKamal,
	} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command("bash", "-c", kamalDeployScript)
	cmd.Env = append(os.Environ(),
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"SINGLESERVER_APP_NAME=web",
		"SINGLESERVER_REPO_DIR="+repoDir,
		"SINGLESERVER_REPO=acme/web",
		"SINGLESERVER_SHA=deadbeef",
		"SINGLESERVER_GITHUB_TOKEN=TOP_SECRET_DEPLOY_TOKEN",
		"SINGLESERVER_GENERATED_DEPLOY_YML=service: web\n",
		"SINGLESERVER_GENERATED_DOCKERFILE=",
		"SINGLESERVER_GENERATED_DOCKERFILE_SOURCE=",
		"SINGLESERVER_ENV_FILE="+filepath.Join(root, "missing.env"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("deploy script failed: %v\n%s", err, out)
	}

	gotToken, err := os.ReadFile(kamalEnvLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotToken) != "UNSET" {
		t.Fatalf("expected SINGLESERVER_GITHUB_TOKEN to be unset before kamal, got %q", gotToken)
	}
}

func TestGitCredentialHelperSendsBasicAuthHeader(t *testing.T) {
	const secret = "ghs_unit_test_token_12345"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+secret))

	var mu sync.Mutex
	var gotAuths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		gotAuths = append(gotAuths, auth)
		mu.Unlock()
		if auth == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="Test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	helper := `!f() { cat >/dev/null; if [ "$1" = get ]; then printf "username=x-access-token\npassword=%s\n" "$SINGLESERVER_GITHUB_TOKEN"; fi; }; f`
	cmd := exec.Command("git",
		"-c", "credential.helper=",
		"-c", "credential."+server.URL+".helper="+helper,
		"ls-remote", server.URL+"/acme/web.git",
	)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"SINGLESERVER_GITHUB_TOKEN="+secret,
	)
	_ = cmd.Run()

	mu.Lock()
	defer mu.Unlock()
	matched := false
	for _, auth := range gotAuths {
		if auth == wantAuth {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("expected git credential helper to send %q, saw %#v", wantAuth, gotAuths)
	}
}
