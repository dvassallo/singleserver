package singleserver

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestParseAddArgsAllowsFlagsAfterRepo(t *testing.T) {
	opts, err := parseAddArgs([]string{
		"acme/marketing-site",
		"--no-deploy",
		"--app-port", "8080",
		"--runtime", "node",
		"--install", "npm ci",
		"--build", "npm run build",
		"--start", "npm start",
		"--non-interactive",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if opts.repo != "acme/marketing-site" {
		t.Fatalf("unexpected repo: %s", opts.repo)
	}
	if !opts.noDeploy {
		t.Fatal("expected no-deploy")
	}
	if !opts.appPortSet || opts.appPort != 8080 {
		t.Fatalf("unexpected app port: set=%v value=%d", opts.appPortSet, opts.appPort)
	}
	if opts.runtime != "node" || opts.installCommand != "npm ci" || opts.buildCommand != "npm run build" || opts.startCommand != "npm start" {
		t.Fatalf("unexpected generated Dockerfile options: %#v", opts)
	}
	if !opts.nonInteractive {
		t.Fatal("expected non-interactive")
	}
}

func TestParseAddArgsUsageMentionsOptions(t *testing.T) {
	_, err := parseAddArgs(nil, io.Discard)
	if err == nil {
		t.Fatal("expected usage error")
	}
	if err.Error() != addUsage {
		t.Fatalf("unexpected usage: %v", err)
	}
}

func TestParseAddArgsRejectsRemovedYesFlag(t *testing.T) {
	_, err := parseAddArgs([]string{"https://github.com/acme/marketing-site", "--yes"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--yes has been removed") {
		t.Fatalf("expected removed --yes error, got %v", err)
	}
}

func TestParseAddArgsAcceptsGitHubURL(t *testing.T) {
	tests := []struct {
		arg  string
		want string
	}{
		{"https://github.com/acme/marketing-site", "acme/marketing-site"},
		{"https://github.com/acme/marketing-site.git", "acme/marketing-site"},
		{"https://github.com/acme/marketing-site/", "acme/marketing-site"},
	}

	for _, tt := range tests {
		opts, err := parseAddArgs([]string{tt.arg}, io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", tt.arg, err)
		}
		if opts.repo != tt.want {
			t.Fatalf("%s: got %s, want %s", tt.arg, opts.repo, tt.want)
		}
	}
}

func TestParseAddArgsRejectsNonGitHubURL(t *testing.T) {
	_, err := parseAddArgs([]string{"https://example.com/acme/marketing-site"}, io.Discard)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestEnsureGitHubSetupReadyExplainsMissingSetup(t *testing.T) {
	err := ensureGitHubSetupReady(NewGitHubClient(t.TempDir()))
	if err == nil {
		t.Fatal("expected missing setup error")
	}
	text := err.Error()
	if !strings.Contains(text, "GitHub is not connected yet") || !strings.Contains(text, "singleserver connect github") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(text, "github.json") {
		t.Fatalf("raw file error leaked: %v", err)
	}
}

func TestEnsureGitHubSetupReadyExplainsIncompleteSetup(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "github.json"), []byte(`{"app_id":123,"webhook_secret":"secret"}`), 0600); err != nil {
		t.Fatal(err)
	}

	err := ensureGitHubSetupReady(NewGitHubClient(dir))
	if err == nil {
		t.Fatal("expected incomplete setup error")
	}
	text := err.Error()
	if !strings.Contains(text, "GitHub App setup is incomplete") || !strings.Contains(text, "singleserver connect github") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPromptAddOptionsUsesDockerfileDefaults(t *testing.T) {
	opts := addOptions{repo: "acme/app", tunnel: "public"}
	var out bytes.Buffer
	got, err := promptAddOptions(opts, strings.NewReader("\n\n\n\n\n"), &out, addPromptContext{
		hasDockerfile: true,
		targetBranch:  "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.healthcheckPathSet {
		t.Fatalf("default readiness path should not be persisted: %#v", got)
	}
	if got.healthcheck != "" {
		t.Fatalf("unexpected external healthcheck: %s", got.healthcheck)
	}
	if got.noDeploy {
		t.Fatal("expected deploy to stay enabled")
	}
	text := out.String()
	if !strings.Contains(text, "Dockerfile found") {
		t.Fatalf("expected Dockerfile prompt output:\n%s", text)
	}
	if !strings.Contains(text, "Equivalent command:") {
		t.Fatalf("expected equivalent command:\n%s", text)
	}
	if !strings.Contains(text, "--non-interactive") {
		t.Fatalf("expected equivalent command to be scriptable:\n%s", text)
	}
}

func TestPromptAddOptionsFlushesBeforeReading(t *testing.T) {
	opts := addOptions{repo: "acme/app", tunnel: "public"}
	out := &flushCountingWriter{}
	_, err := promptAddOptions(opts, strings.NewReader("\n\n\n\n\n"), out, addPromptContext{
		hasDockerfile: true,
		targetBranch:  "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.flushes < 4 {
		t.Fatalf("expected each interactive prompt to flush before reading, got %d flushes\n%s", out.flushes, out.String())
	}
}

type flushCountingWriter struct {
	bytes.Buffer
	flushes int
}

func (w *flushCountingWriter) Flush() error {
	w.flushes++
	return nil
}

func TestPromptAddOptionsGeneratedNodeStaticBuild(t *testing.T) {
	input := strings.Join([]string{
		"node",
		"npm ci",
		"npm run build",
		"dist",
		"",
		"",
		"",
		"",
		"n",
	}, "\n") + "\n"
	var out bytes.Buffer
	got, err := promptAddOptions(addOptions{repo: "acme/site", tunnel: "public"}, strings.NewReader(input), &out, addPromptContext{
		hasDockerfile: false,
		targetBranch:  "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.runtime != "node" || got.installCommand != "npm ci" || got.buildCommand != "npm run build" || got.staticDir != "dist" {
		t.Fatalf("unexpected generated static options: %#v", got)
	}
	if got.startCommand != "" || got.appPortSet {
		t.Fatalf("static build should not prompt for start/app port: %#v", got)
	}
	if !got.noDeploy {
		t.Fatal("expected deploy to be disabled")
	}
	text := out.String()
	if !strings.Contains(text, "--runtime 'node'") || !strings.Contains(text, "--static-dir 'dist'") || !strings.Contains(text, "--no-deploy") {
		t.Fatalf("unexpected equivalent command:\n%s", text)
	}
}

func TestPromptAddOptionsGeneratedBunDynamicApp(t *testing.T) {
	input := strings.Join([]string{
		"bun",
		"bun install --frozen-lockfile",
		"",
		"",
		"bun run start",
		"abc",
		"3000",
		"",
		"/ready",
		"https://app.example.com/ready",
		"",
		"y",
	}, "\n") + "\n"
	var out bytes.Buffer
	got, err := promptAddOptions(addOptions{repo: "acme/app", tunnel: "public"}, strings.NewReader(input), &out, addPromptContext{
		hasDockerfile: false,
		targetBranch:  "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.runtime != "bun" || got.installCommand != "bun install --frozen-lockfile" || got.startCommand != "bun run start" {
		t.Fatalf("unexpected generated dynamic options: %#v", got)
	}
	if !got.appPortSet || got.appPort != 3000 {
		t.Fatalf("unexpected app port: %#v", got)
	}
	if !got.healthcheckPathSet || got.healthcheckPath != "/ready" {
		t.Fatalf("unexpected readiness path: %#v", got)
	}
	if got.healthcheck != "https://app.example.com/ready" {
		t.Fatalf("unexpected external healthcheck: %s", got.healthcheck)
	}
	if got.noDeploy {
		t.Fatal("expected deploy to stay enabled")
	}
	if !strings.Contains(out.String(), "Enter a port from 1 to 65535.") {
		t.Fatalf("expected invalid port guidance:\n%s", out.String())
	}
}

func TestAddOptionsUseExplicitDomains(t *testing.T) {
	opts := addOptions{repo: "acme/scoreboard", hosts: []string{"scoreboard.example.com", "www.scoreboard.example.com"}}
	app, entry, err := opts.app()
	if err != nil {
		t.Fatal(err)
	}

	if len(app.Hosts) != 2 || app.Hosts[0] != "scoreboard.example.com" || app.Hosts[1] != "www.scoreboard.example.com" {
		t.Fatalf("unexpected hosts: %#v", app.Hosts)
	}
	if len(entry.hosts) != 2 || entry.hosts[0] != "scoreboard.example.com" || entry.hosts[1] != "www.scoreboard.example.com" {
		t.Fatalf("unexpected entry hosts: %#v", entry.hosts)
	}
}

func TestParseAddArgsAcceptsRepeatedDomains(t *testing.T) {
	opts, err := parseAddArgs([]string{
		"https://github.com/acme/scoreboard",
		"--domain", "scoreboard.example.com",
		"--domain", "www.scoreboard.example.com",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !opts.hostsSet {
		t.Fatal("expected hostsSet")
	}
	if len(opts.hosts) != 2 || opts.hosts[0] != "scoreboard.example.com" || opts.hosts[1] != "www.scoreboard.example.com" {
		t.Fatalf("unexpected domains: %#v", opts.hosts)
	}
}

func TestAppendAppToConfigYAML(t *testing.T) {
	body := []byte(`apps:
  - acme/scoreboard
`)
	updated, err := appendAppToConfigYAML(body, addAppEntry{
		repo:            "acme/marketing-site",
		hosts:           []string{"marketing.example.com", "www.marketing.example.com"},
		healthcheck:     "https://marketing.example.com/up",
		healthcheckPath: "/up",
		runtime:         "node",
		installCommand:  "npm ci",
		buildCommand:    "npm run build",
		startCommand:    "npm start",
		appPort:         8080,
		appPortSet:      true,
	})
	if err != nil {
		t.Fatal(err)
	}

	var config Config
	if err := yaml.Unmarshal(updated, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Apps) != 2 {
		t.Fatalf("expected 2 apps, got %d", len(config.Apps))
	}
	app := config.Apps[1]
	if app.Repo != "acme/marketing-site" {
		t.Fatalf("unexpected repo: %s", app.Repo)
	}
	if app.Healthcheck != "https://marketing.example.com/up" {
		t.Fatalf("unexpected healthcheck: %s", app.Healthcheck)
	}
	if app.AppPort != 8080 {
		t.Fatalf("unexpected app port: %d", app.AppPort)
	}
	if app.HealthcheckPath != "/up" {
		t.Fatalf("unexpected healthcheck path: %s", app.HealthcheckPath)
	}
	if app.Runtime != "node" || app.InstallCommand != "npm ci" || app.BuildCommand != "npm run build" || app.StartCommand != "npm start" {
		t.Fatalf("unexpected generated Dockerfile config: %#v", app)
	}
}

func TestAppendAppToConfigYAMLWritesStaticRuntime(t *testing.T) {
	updated, err := appendAppToConfigYAML(nil, addAppEntry{
		repo:      "acme/homepage",
		runtime:   "static",
		staticDir: ".",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := string(updated)
	if !strings.Contains(got, "runtime: static") {
		t.Fatalf("runtime missing:\n%s", got)
	}
	if strings.Contains(got, "static_dir") {
		t.Fatalf("default static_dir should be omitted:\n%s", got)
	}
}

func TestParseAddArgsStaticDir(t *testing.T) {
	opts, err := parseAddArgs([]string{
		"https://github.com/acme/marketing-site",
		"--runtime", "bun",
		"--install", "bun install --frozen-lockfile",
		"--build", "bun run build",
		"--static-dir", "dist",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	app, entry, err := opts.app()
	if err != nil {
		t.Fatal(err)
	}
	if app.Runtime != "bun" || app.StaticDir != "dist" {
		t.Fatalf("unexpected app: %#v", app)
	}
	if entry.runtime != "bun" || entry.staticDir != "dist" {
		t.Fatalf("unexpected config entry: %#v", entry)
	}
}

func TestAppendAppToConfigYAMLUsesScalarForRepoOnly(t *testing.T) {
	updated, err := appendAppToConfigYAML(nil, addAppEntry{repo: "acme/arcade-games"})
	if err != nil {
		t.Fatal(err)
	}
	if string(updated) != "apps:\n  - acme/arcade-games\n" {
		t.Fatalf("unexpected yaml:\n%s", updated)
	}
}

func TestAppendAppToConfigYAMLRejectsDuplicateAppName(t *testing.T) {
	body := []byte(`apps:
  - alice/homepage
`)
	_, err := appendAppToConfigYAML(body, addAppEntry{repo: "bob/homepage"})
	if err == nil {
		t.Fatal("expected duplicate app name error")
	}
	if !strings.Contains(err.Error(), "duplicate app name in config") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestEscapeContentPath(t *testing.T) {
	got := escapeContentPath("config/deploy.yml")
	if got != "config/deploy.yml" {
		t.Fatalf("unexpected path: %s", got)
	}
}

func TestParseAddArgsCollectsEnvFlags(t *testing.T) {
	opts, err := parseAddArgs([]string{"--env", "FOO=bar", "--env", "BAZ=qux qux", "acme/app"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if opts.env["FOO"] != "bar" || opts.env["BAZ"] != "qux qux" {
		t.Fatalf("unexpected env from flags: %#v", opts.env)
	}
}

func TestParseAddArgsRejectsEnvWithoutEquals(t *testing.T) {
	if _, err := parseAddArgs([]string{"--env", "NOTKV", "acme/app"}, io.Discard); err == nil {
		t.Fatal("expected error for --env without =")
	}
}

func TestPromptAddOptionsCollectsEnv(t *testing.T) {
	input := strings.Join([]string{
		"",                      // app domain
		"",                      // healthcheck path (default)
		"",                      // external healthcheck URL
		"SESSION_SECRET=s3cret", // env var
		"bad-line",              // invalid, re-prompts
		"PORT=8080",             // env var
		"",                      // finish env
		"n",                     // deploy now?
	}, "\n") + "\n"
	var out bytes.Buffer
	got, err := promptAddOptions(addOptions{repo: "acme/app", tunnel: "public"}, strings.NewReader(input), &out, addPromptContext{
		hasDockerfile: true,
		targetBranch:  "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.env["SESSION_SECRET"] != "s3cret" || got.env["PORT"] != "8080" {
		t.Fatalf("unexpected collected env: %#v", got.env)
	}
	if !strings.Contains(out.String(), "set SESSION_SECRET") {
		t.Fatalf("expected confirmation that the var was set:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "--env 'SESSION_SECRET=s3cret'") {
		t.Fatalf("expected env in the equivalent command:\n%s", out.String())
	}
}

func TestPromptAddOptionsTunnelDefaultsToPublic(t *testing.T) {
	opts := addOptions{repo: "acme/app"}
	var out bytes.Buffer
	got, err := promptAddOptions(opts, strings.NewReader("\n\n\n\n\n\n"), &out, addPromptContext{
		hasDockerfile: true,
		targetBranch:  "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.tunnel != string(TunnelPublic) {
		t.Fatalf("pressing Enter should keep the default public tunnel, got %q", got.tunnel)
	}
}

func TestAddOptionsPersistPrivateTunnel(t *testing.T) {
	opts := addOptions{repo: "acme/scoreboard", tunnel: "private"}
	app, entry, err := opts.app()
	if err != nil {
		t.Fatal(err)
	}

	if app.Tunnel != "private" {
		t.Fatalf("expected private tunnel on the runtime config, got %q", app.Tunnel)
	}
	if entry.tunnel != "private" {
		t.Fatalf("expected private tunnel on the persisted entry, got %q", entry.tunnel)
	}
	if len(app.Hosts) != 1 || app.Hosts[0] != "scoreboard" {
		t.Fatalf("unexpected hosts: %#v", app.Hosts)
	}
	if len(entry.hosts) != 1 || entry.hosts[0] != "scoreboard" {
		t.Fatalf("unexpected entry hosts: %#v", entry.hosts)
	}

	updated, err := appendAppToConfigYAML(nil, entry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), "tunnel: private") {
		t.Fatalf("expected tunnel to persist:\n%s", updated)
	}
}

func TestAddOptionsDoNotPersistPublicTunnel(t *testing.T) {
	opts := addOptions{repo: "acme/scoreboard", tunnel: "public"}
	app, entry, err := opts.app()
	if err != nil {
		t.Fatal(err)
	}
	if app.Tunnel != "public" {
		t.Fatalf("expected public tunnel, got %q", app.Tunnel)
	}
	if len(app.Hosts) != 0 {
		t.Fatalf("public apps should not get an implied host: %#v", app.Hosts)
	}
	updated, err := appendAppToConfigYAML(nil, entry)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(updated), "tunnel:") {
		t.Fatalf("the default tunnel should stay out of the config:\n%s", updated)
	}
}

func TestRollbackSyncedHostsSurfacesFailures(t *testing.T) {
	original := syncAppDomainFunc
	t.Cleanup(func() { syncAppDomainFunc = original })
	var rolledBack []string
	syncAppDomainFunc = func(app AppConfig, hostname string, add bool, w io.Writer) error {
		if add {
			t.Fatalf("rollback must only remove, got add for %s", hostname)
		}
		rolledBack = append(rolledBack, hostname)
		if hostname == "b.example.com" {
			return errors.New("serve off failed")
		}
		return nil
	}

	app := AppConfig{Name: "scoreboard"}
	err := rollbackSyncedHosts(app, []string{"a.example.com", "b.example.com", "c.example.com"})
	if err == nil || !strings.Contains(err.Error(), "rollback of b.example.com failed") {
		t.Fatalf("expected the failed host surfaced, got: %v", err)
	}
	if len(rolledBack) != 3 {
		t.Fatalf("every host must be attempted even after a failure, got %v", rolledBack)
	}
}

func TestAddOptionsPrivateDefaultHostSanitizesDotsAndUnderscores(t *testing.T) {
	for _, repo := range []string{"acme/my.app", "acme/my_app"} {
		t.Run(repo, func(t *testing.T) {
			app, entry, err := (addOptions{repo: repo, tunnel: "private"}).app()
			if err != nil {
				t.Fatal(err)
			}
			if len(app.Hosts) != 1 || app.Hosts[0] != "my-app" {
				t.Fatalf("expected DNS-safe private host, got %#v", app.Hosts)
			}
			if len(entry.hosts) != 1 || entry.hosts[0] != "my-app" {
				t.Fatalf("expected DNS-safe entry host, got %#v", entry.hosts)
			}
		})
	}
}

func TestAddAppEntryIsScalarFalseForPrivateAppWithoutHosts(t *testing.T) {
	entry := addAppEntry{repo: "acme/scoreboard", tunnel: TunnelPrivate}
	if entry.isScalar() {
		t.Fatal("private app without hosts must not collapse to a scalar YAML entry")
	}
	updated, err := appendAppToConfigYAML(nil, entry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), "tunnel: private") {
		t.Fatalf("expected tunnel: private persisted:\n%s", updated)
	}
}

func TestEnsureTailscaleServicesReadyRespectsNonInteractiveCLIMode(t *testing.T) {
	t.Setenv("SINGLESERVER_STATE_DIR", t.TempDir())
	t.Setenv("TAILSCALE_OAUTH_CLIENT_ID", "")
	t.Setenv("TAILSCALE_OAUTH_CLIENT_SECRET", "")

	origInteractive := addPromptInteractiveFunc
	origInput := addPromptInput
	origOutput := commandOutputFunc
	t.Cleanup(func() {
		addPromptInteractiveFunc = origInteractive
		addPromptInput = origInput
		commandOutputFunc = origOutput
	})
	addPromptInteractiveFunc = func() bool { return true }
	addPromptInput = strings.NewReader("should-not-be-read\n")
	commandOutputFunc = func(timeout time.Duration, name string, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "version":
			return "1.84.0", nil
		case "status --json":
			return `{"BackendState":"Running","Self":{"DNSName":"box.corp.ts.net.","Tags":["tag:singleserver"]}}`, nil
		default:
			return "", errors.New("unexpected command")
		}
	}

	var out bytes.Buffer
	err := withCLIMode(cliMode{NonInteractive: true}, func() error {
		return ensureTailscaleServicesReady(&out)
	})
	if !errors.Is(err, errTailscaleOAuthMissing) {
		t.Fatalf("expected errTailscaleOAuthMissing without prompting, got %v (output:\n%s)", err, out.String())
	}
	if out.Len() != 0 {
		t.Fatalf("expected no interactive prompt output in non-interactive mode, got:\n%s", out.String())
	}
}
