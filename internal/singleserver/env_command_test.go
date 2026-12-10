package singleserver

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupEnvTestApp(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "apps.yml")
	t.Setenv("SINGLESERVER_CONFIG", configPath)
	t.Setenv("SINGLESERVER_STATE_DIR", dir)
	if err := os.WriteFile(configPath, []byte("apps:\n  - acme/scoreboard\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestEnvCommandWritesServerSideEnv(t *testing.T) {
	setupEnvTestApp(t)

	var out bytes.Buffer
	if err := cliEnv([]string{"set", "scoreboard", "DATABASE_URL=sqlite:///storage/app.db"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "scoreboard\tnext\tpending\tdeploy with `singleserver deploy acme/scoreboard`") {
		t.Fatalf("expected next deploy message, got:\n%s", out.String())
	}
	values, err := loadAppEnv("scoreboard")
	if err != nil {
		t.Fatal(err)
	}
	if values["DATABASE_URL"] != "sqlite:///storage/app.db" {
		t.Fatalf("unexpected DATABASE_URL: %q", values["DATABASE_URL"])
	}
}

func TestEnvSetValueFromStdin(t *testing.T) {
	setupEnvTestApp(t)

	origStdin := envStdin
	t.Cleanup(func() { envStdin = origStdin })

	envStdin = strings.NewReader("  sk_live_'abc=123'  \r\n")
	var out bytes.Buffer
	if err := cliEnv([]string{"set", "scoreboard", "STRIPE_KEY", "--stdin", "--non-interactive"}, &out); err != nil {
		t.Fatal(err)
	}
	values, err := loadAppEnv("scoreboard")
	if err != nil {
		t.Fatal(err)
	}
	if got := values["STRIPE_KEY"]; got != "  sk_live_'abc=123'  " {
		t.Fatalf("unexpected STRIPE_KEY: %q", got)
	}

	// Flag before app name and empty value from stdin.
	envStdin = strings.NewReader("")
	out.Reset()
	if err := cliEnv([]string{"set", "--stdin", "scoreboard", "EMPTY_KEY", "--non-interactive"}, &out); err != nil {
		t.Fatal(err)
	}
	values, err = loadAppEnv("scoreboard")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := values["EMPTY_KEY"]; !ok || got != "" {
		t.Fatalf("expected empty EMPTY_KEY, got ok=%v val=%q", ok, got)
	}
}

func TestEnvSetBulkFromStdin(t *testing.T) {
	setupEnvTestApp(t)

	origStdin := envStdin
	t.Cleanup(func() { envStdin = origStdin })
	envStdin = strings.NewReader("# comment\n\nAPI_KEY=secret=val\nGREETING=hello world\r\n")

	var out bytes.Buffer
	if err := cliEnv([]string{"set", "scoreboard", "--stdin", "--non-interactive"}, &out); err != nil {
		t.Fatal(err)
	}
	values, err := loadAppEnv("scoreboard")
	if err != nil {
		t.Fatal(err)
	}
	if values["API_KEY"] != "secret=val" || values["GREETING"] != "hello world" {
		t.Fatalf("unexpected bulk values: %#v", values)
	}
	if !strings.Contains(out.String(), "scoreboard\tenv\tok\tAPI_KEY\tset") || !strings.Contains(out.String(), "scoreboard\tenv\tok\tGREETING\tset") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

func TestEnvSetFromEnv(t *testing.T) {
	setupEnvTestApp(t)
	t.Setenv("MY_APP_SECRET", "s3cr3t-value")

	var out bytes.Buffer
	if err := cliEnv([]string{"set", "scoreboard", "MY_APP_SECRET", "--from-env", "--non-interactive"}, &out); err != nil {
		t.Fatal(err)
	}
	values, err := loadAppEnv("scoreboard")
	if err != nil {
		t.Fatal(err)
	}
	if values["MY_APP_SECRET"] != "s3cr3t-value" {
		t.Fatalf("unexpected MY_APP_SECRET: %q", values["MY_APP_SECRET"])
	}
}

func TestEnvSetValidationErrors(t *testing.T) {
	setupEnvTestApp(t)

	origStdin := envStdin
	t.Cleanup(func() { envStdin = origStdin })

	cases := []struct {
		name    string
		args    []string
		stdin   string
		wantErr string
	}{
		{
			name:    "combine stdin and from-env",
			args:    []string{"set", "scoreboard", "K", "--stdin", "--from-env", "--non-interactive"},
			wantErr: "cannot combine --stdin and --from-env",
		},
		{
			name:    "key=value with stdin",
			args:    []string{"set", "scoreboard", "K=V", "--stdin", "--non-interactive"},
			stdin:   "V",
			wantErr: "cannot pass KEY=value with --stdin",
		},
		{
			name:    "key=value with from-env",
			args:    []string{"set", "scoreboard", "K=V", "--from-env", "--non-interactive"},
			wantErr: "cannot pass KEY=value with --from-env",
		},
		{
			name:    "unset env var with from-env",
			args:    []string{"set", "scoreboard", "SINGLESERVER_TEST_UNSET_VAR_XYZ", "--from-env", "--non-interactive"},
			wantErr: "is not set",
		},
		{
			name:    "empty bulk stdin",
			args:    []string{"set", "scoreboard", "--stdin", "--non-interactive"},
			stdin:   "\n# only comment\n",
			wantErr: "no env vars provided on stdin",
		},
		{
			name:    "embedded newline via stdin",
			args:    []string{"set", "scoreboard", "MULTI", "--stdin", "--non-interactive"},
			stdin:   "line1\nline2\n",
			wantErr: "cannot contain newlines",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			envStdin = strings.NewReader(tc.stdin)
			var out bytes.Buffer
			err := cliEnv(tc.args, &out)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}
