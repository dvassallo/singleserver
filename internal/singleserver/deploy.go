package singleserver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "embed"
)

type DeployManager struct {
	logger *log.Logger
	github *GitHubClient

	mu     sync.Mutex
	queues map[string]chan DeployRequest
}

type DeployRequest struct {
	App            AppConfig
	Repo           string
	Branch         string
	SHA            string
	InstallationID int64
	Token          string
	RunID          string
}

//go:embed deploy_script.sh
var kamalDeployScript string

func NewDeployManager(logger *log.Logger, github *GitHubClient) *DeployManager {
	return &DeployManager{
		logger: logger,
		github: github,
		queues: map[string]chan DeployRequest{},
	}
}

func (m *DeployManager) Enqueue(req DeployRequest) string {
	if req.RunID == "" {
		req.RunID = fmt.Sprintf("%s-%d", req.App.Name, time.Now().UnixMilli())
	}

	m.mu.Lock()
	queue := m.queues[req.App.Name]
	if queue == nil {
		queue = make(chan DeployRequest, 32)
		m.queues[req.App.Name] = queue
		go m.worker(req.App.Name, queue)
	}
	m.mu.Unlock()

	queue <- req
	return req.RunID
}

func (m *DeployManager) worker(appName string, queue <-chan DeployRequest) {
	for req := range queue {
		_, _ = m.run(req)
	}
}

// reportStatus asks for the token again: a deploy can outlive the cached
// installation token it started with, and GitHub rejects an expired one.
func (m *DeployManager) reportStatus(req DeployRequest, state string, description string, logf func(string, ...any)) {
	var (
		token string
		err   error
	)
	if req.InstallationID != 0 {
		token, err = m.github.DeployToken(req.InstallationID)
	} else if external := strings.TrimSpace(req.Token); external != "" {
		token = external
	} else {
		token, err = m.github.DeployToken(req.InstallationID)
	}
	if err == nil {
		err = m.github.CreateCommitStatus(req.Repo, req.SHA, token, state, description)
	}
	if err != nil {
		if logf == nil && m.logger != nil {
			logf = m.logger.Printf
		}
		if logf != nil {
			logf("[deploy:%s] could not report %s status to GitHub: %v", req.RunID, state, err)
		}
	}
}

func (m *DeployManager) run(req DeployRequest) (DeployTiming, error) {
	unlock, err := acquireAppDeployLock(req.App.Name)
	if err != nil {
		m.logger.Printf("[deploy:%s] failed to acquire deploy lock: %v", req.RunID, err)
		return DeployTiming{}, err
	}
	defer unlock()

	runLog := newDeployRunLogger(m.logger, req.App.Name)
	defer runLog.Close()

	start := time.Now()
	runLog.Printf("[deploy:%s] start %s@%s (%s) -> %s", req.RunID, req.Repo, req.SHA, req.Branch, req.App.Name)

	token := strings.TrimSpace(req.Token)
	if token == "" {
		var tokenErr error
		token, tokenErr = m.github.DeployToken(req.InstallationID)
		if tokenErr != nil {
			runLog.Printf("[deploy:%s] failed to get GitHub token: %v", req.RunID, tokenErr)
			return DeployTiming{}, tokenErr
		}
	}

	skipStatus := truthyEnv("SINGLESERVER_SKIP_COMMIT_STATUS")
	if !skipStatus {
		_ = m.github.CreateCommitStatus(req.Repo, req.SHA, token, "pending", "Single Server deploying "+req.App.Name)
	}

	timing, err := m.runKamal(req, token, runLog)
	if err == nil {
		err = m.runHealthcheck(req.App, req.RunID, runLog)
	}
	if err != nil {
		if !skipStatus {
			m.reportStatus(req, "failure", "Single Server deploy failed: "+err.Error(), runLog.Printf)
		}
		runLog.Printf("[deploy:%s] failed after %dms: %v", req.RunID, time.Since(start).Milliseconds(), err)
		return DeployTiming{}, err
	}

	if !skipStatus {
		m.reportStatus(req, "success", fmt.Sprintf("Single Server deployed in %dms", timing.TotalMS), runLog.Printf)
	}
	runLog.Printf("[deploy:%s] success total_ms=%d", req.RunID, timing.TotalMS)
	m.pruneAfterDeploy(req.RunID, runLog.Printf)
	return timing, nil
}

type DeployTiming struct {
	TotalMS int64
	Line    string
}

func (m *DeployManager) runKamal(req DeployRequest, token string, runLog *deployRunLogger) (DeployTiming, error) {
	app, err := appWithServerSecrets(req.App)
	if err != nil {
		return DeployTiming{}, err
	}
	req.App = app
	generatedDeployYAML, err := GeneratedDeployYAML(req.App)
	if err != nil {
		return DeployTiming{}, err
	}
	generatedDockerfile, err := GeneratedDockerfile(req.App)
	if err != nil {
		return DeployTiming{}, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), req.App.DeployTimeoutDuration())
	defer cancel()

	command := exec.CommandContext(ctx, "bash", "-lc", kamalDeployScript)
	command.Env = append(os.Environ(),
		// The systemd unit runs the daemon without HOME set, so Kamal can't expand
		// a ~/.ssh key path in a repo-provided deploy config and falls back to
		// password auth. Pin HOME to root's home so ~ resolves like it does in the CLI.
		"HOME=/root",
		"SINGLESERVER_APP_NAME="+req.App.Name,
		"SINGLESERVER_REPO_DIR="+req.App.RepoDir,
		"SINGLESERVER_REPO="+req.Repo,
		"SINGLESERVER_SHA="+req.SHA,
		"SINGLESERVER_GITHUB_TOKEN="+token,
		"SINGLESERVER_GENERATED_DEPLOY_YML="+string(generatedDeployYAML),
		"SINGLESERVER_GENERATED_DOCKERFILE="+generatedDockerfile.Dockerfile,
		"SINGLESERVER_GENERATED_DOCKERFILE_SOURCE="+generatedDockerfile.Source,
		"SINGLESERVER_ENV_FILE="+appEnvPath(req.App.Name),
	)

	var combined lockedBuffer
	stdoutLogger := &lineLogger{prefix: "[deploy:" + req.RunID + "] out: ", logger: runLog, sink: &combined}
	stderrLogger := &lineLogger{prefix: "[deploy:" + req.RunID + "] err: ", logger: runLog, sink: &combined}
	command.Stdout = stdoutLogger
	command.Stderr = stderrLogger

	start := time.Now()
	err = command.Run()
	stdoutLogger.flush()
	stderrLogger.flush()
	if ctx.Err() == context.DeadlineExceeded {
		return DeployTiming{}, fmt.Errorf("deploy timed out after %s", req.App.DeployTimeoutDuration())
	}
	if err != nil {
		return DeployTiming{}, err
	}

	output := combined.String()
	timingLine := ""
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "timing ") {
			timingLine = line
			break
		}
	}
	totalMS := time.Since(start).Milliseconds()
	if match := regexp.MustCompile(`total_ms=(\d+)`).FindStringSubmatch(timingLine); len(match) == 2 {
		if parsed, parseErr := strconv.ParseInt(match[1], 10, 64); parseErr == nil {
			totalMS = parsed
		}
	}
	return DeployTiming{TotalMS: totalMS, Line: timingLine}, nil
}

func (m *DeployManager) runHealthcheck(app AppConfig, runID string, runLog *deployRunLogger) error {
	if app.Healthcheck == "" {
		return nil
	}

	client := healthcheckClient()
	if app.IsPrivate() || isTailnetURL(app.Healthcheck) {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	deadline := time.Now().Add(2 * time.Minute)
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, app.Healthcheck, nil)
		if err != nil {
			cancel()
			return err
		}
		res, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			if res.StatusCode >= 200 && res.StatusCode < 400 {
				cancel()
				runLog.Printf("[deploy:%s] healthcheck ok %s", runID, app.Healthcheck)
				return nil
			}
			lastErr = fmt.Errorf("healthcheck %s returned %d", app.Healthcheck, res.StatusCode)
		} else {
			lastErr = err
		}
		cancel()
		time.Sleep(2 * time.Second)
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("healthcheck %s did not become ready", app.Healthcheck)
}

func healthcheckClient() *http.Client {
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialer := net.Dialer{Timeout: 5 * time.Second}
			return dialer.DialContext(ctx, network, "1.1.1.1:53")
		},
	}
	dialer := &net.Dialer{
		Timeout:  5 * time.Second,
		Resolver: resolver,
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	return &http.Client{
		Timeout:   5 * time.Second,
		Transport: transport,
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type lineLogger struct {
	prefix string
	logger linePrinter
	sink   *lockedBuffer
	buf    bytes.Buffer
}

func (l *lineLogger) Write(p []byte) (int, error) {
	_, _ = l.sink.Write(p)
	for _, b := range p {
		if b == '\n' {
			l.flush()
			continue
		}
		_ = l.buf.WriteByte(b)
	}
	return len(p), nil
}

func (l *lineLogger) flush() {
	line := redact(l.buf.String())
	l.buf.Reset()
	if line != "" {
		l.logger.Print(l.prefix + line)
	}
}

func redact(line string) string {
	return regexp.MustCompile(`x-access-token:[^@]+@github\.com`).ReplaceAllString(line, "x-access-token:REDACTED@github.com")
}
