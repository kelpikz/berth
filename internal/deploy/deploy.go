package deploy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"berth/internal/cleanup"
	"berth/internal/config"
	"berth/internal/docker"
	"berth/internal/gitops"
	"berth/internal/health"
	"berth/internal/process"
	"berth/internal/sysinfo"
)

var (
	ErrBusy     = errors.New("another deploy or maintenance task is already in progress")
	ErrNotFound = errors.New("deploy run not found")
)

const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"

	maxHistoryRecords = 50
	maxLogLinesPerRun = 1500
)

// healthRetryDelay is a variable so that tests can make it shorter.
var healthRetryDelay = 2 * time.Second

type LogLine struct {
	Seq  int       `json:"seq"`
	Time time.Time `json:"time"`
	Text string    `json:"text"`
}

type Record struct {
	ID         string     `json:"id"`
	AppID      string     `json:"app_id"`
	AppName    string     `json:"app_name"`
	AppType    string     `json:"app_type"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	DurationMS int64      `json:"duration_ms,omitempty"`
	OldSHA     string     `json:"old_sha,omitempty"`
	NewSHA     string     `json:"new_sha,omitempty"`
	Error      string     `json:"error,omitempty"`
	Logs       []LogLine  `json:"logs,omitempty"`

	RepoPath       string `json:"repo_path,omitempty"`
	ComposeService string `json:"compose_service,omitempty"`

	// FromContainer is set when Berth updates itself.
	FromContainer string `json:"from_container,omitempty"`
}

type Summary struct {
	ID         string     `json:"id"`
	AppID      string     `json:"app_id"`
	AppName    string     `json:"app_name"`
	AppType    string     `json:"app_type"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	DurationMS int64      `json:"duration_ms,omitempty"`
	OldSHA     string     `json:"old_sha,omitempty"`
	NewSHA     string     `json:"new_sha,omitempty"`
	Error      string     `json:"error,omitempty"`
	LogCount   int        `json:"log_count"`
}

type activeRun struct {
	mu   sync.Mutex
	rec  Record
	subs map[chan LogLine]struct{}
	done chan struct{}
}

func (r *activeRun) appendLine(text string) {
	text = strings.TrimRight(text, "\r\n")
	if text == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	line := LogLine{
		Seq:  len(r.rec.Logs) + 1,
		Time: time.Now().UTC(),
		Text: text,
	}
	if len(r.rec.Logs) < maxLogLinesPerRun {
		r.rec.Logs = append(r.rec.Logs, line)
	}
	for ch := range r.subs {
		select {
		case ch <- line:
		default:
			// Drop if a slow browser tab is completely stalled.
		}
	}
}

func (r *activeRun) snapshot() Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := r.rec
	cp.Logs = append([]LogLine(nil), r.rec.Logs...)
	return cp
}

func (r *activeRun) subscribe() (history []LogLine, ch chan LogLine, done <-chan struct{}, unsub func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	history = append([]LogLine(nil), r.rec.Logs...)
	ch = make(chan LogLine, 128)
	r.subs[ch] = struct{}{}
	return history, ch, r.done, func() {
		r.mu.Lock()
		delete(r.subs, ch)
		r.mu.Unlock()
	}
}

func (r *activeRun) finish(status, errMsg string) Record {
	now := time.Now().UTC()
	r.mu.Lock()
	r.rec.Status = status
	r.rec.FinishedAt = &now
	r.rec.DurationMS = now.Sub(r.rec.StartedAt).Milliseconds()
	r.rec.Error = errMsg
	cp := r.rec
	cp.Logs = append([]LogLine(nil), r.rec.Logs...)
	close(r.done)
	r.mu.Unlock()
	return cp
}

type Manager struct {
	saveMu      sync.Mutex // Held while history.json is written.
	mu          sync.Mutex
	active      *activeRun
	history     []Record
	dataDir     string
	cleanupCfg  config.CleanupConfig
	lastCleanup *cleanup.Result
	seq         atomic.Uint64
}

func NewManager(dataDir string, cleanupCfg config.CleanupConfig) (*Manager, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data_dir %q: %w", dataDir, err)
	}
	m := &Manager{
		dataDir:    dataDir,
		cleanupCfg: cleanupCfg,
	}
	m.loadHistory()
	return m, nil
}

func (m *Manager) Active() *Summary {
	m.mu.Lock()
	a := m.active
	m.mu.Unlock()
	if a == nil {
		return nil
	}
	s := toSummary(a.snapshot())
	return &s
}

func (m *Manager) LastCleanup() *cleanup.Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastCleanup == nil {
		return nil
	}
	cp := *m.lastCleanup
	return &cp
}

func (m *Manager) History() []Summary {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Summary, 0, len(m.history)+1)
	if m.active != nil {
		out = append(out, toSummary(m.active.snapshot()))
	}
	for _, r := range m.history {
		out = append(out, toSummary(r))
	}
	return out
}

// LastSuccess returns when the last successful deploy of the app finished.
// It ignores deploys from before the app got its current settings.
func (m *Manager) LastSuccess(app config.AppConfig) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.history {
		if r.AppID == app.ID && r.AppType == app.Type && r.RepoPath == app.Path && r.ComposeService == app.ComposeService &&
			r.Status == StatusSucceeded && r.FinishedAt != nil {
			return *r.FinishedAt
		}
	}
	return time.Time{}
}

func (m *Manager) GetRecord(id string) (Record, bool) {
	m.mu.Lock()
	a := m.active
	if a != nil && a.rec.ID == id {
		m.mu.Unlock()
		return a.snapshot(), true
	}
	for _, r := range m.history {
		if r.ID == id {
			m.mu.Unlock()
			return r, true
		}
	}
	m.mu.Unlock()
	return Record{}, false
}

// Subscribe attaches to an active run if it matches id, or returns the finished record.
func (m *Manager) Subscribe(id string) (active bool, initial Record, ch chan LogLine, done <-chan struct{}, unsub func(), err error) {
	m.mu.Lock()
	a := m.active
	if a != nil && a.rec.ID == id {
		m.mu.Unlock()
		hist, subCh, doneCh, cancel := a.subscribe()
		snap := a.snapshot()
		snap.Logs = hist
		return true, snap, subCh, doneCh, cancel, nil
	}
	for _, r := range m.history {
		if r.ID == id {
			m.mu.Unlock()
			return false, r, nil, nil, func() {}, nil
		}
	}
	m.mu.Unlock()
	return false, Record{}, nil, nil, func() {}, ErrNotFound
}

// RunCleanup runs Docker cleanup under the global deploy lock so it never races with a build.
func (m *Manager) RunCleanup(ctx context.Context, trigger string) (cleanup.Result, error) {
	m.mu.Lock()
	if m.active != nil {
		m.mu.Unlock()
		return cleanup.Result{}, ErrBusy
	}
	// Reserve the global lock with a synthetic active run so deploys wait cleanly.
	run := &activeRun{
		rec: Record{
			ID:        m.nextID("cleanup"),
			AppID:     "_system",
			AppName:   "Docker Cleanup",
			AppType:   "maintenance",
			Status:    StatusRunning,
			StartedAt: time.Now().UTC(),
		},
		subs: make(map[chan LogLine]struct{}),
		done: make(chan struct{}),
	}
	m.active = run
	m.mu.Unlock()

	res := cleanup.Run(ctx, m.cleanupCfg, trigger, run.appendLine)
	status := StatusSucceeded
	if !res.Success {
		status = StatusFailed
	}
	finished := run.finish(status, res.Error)

	m.mu.Lock()
	m.active = nil
	resCopy := res
	m.lastCleanup = &resCopy
	m.prependHistoryLocked(finished)
	m.mu.Unlock()
	_ = m.saveHistory()
	return res, nil
}

// WhenIdle runs fn, and no deploy or cleanup can start before it returns.
// It must be quick, because it also blocks the status page.
func (m *Manager) WhenIdle(fn func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active != nil {
		return ErrBusy
	}
	return fn()
}

// Start launches a background deploy for app. Only one deploy can run globally at a time.
func (m *Manager) Start(ctx context.Context, app config.AppConfig, onDone func(appID string)) (Summary, error) {
	m.mu.Lock()
	if m.active != nil {
		m.mu.Unlock()
		return Summary{}, ErrBusy
	}

	run := &activeRun{
		rec: Record{
			ID:        m.nextID(app.ID),
			AppID:     app.ID,
			AppName:   app.Name,
			AppType:   app.Type,
			Status:    StatusRunning,
			StartedAt: time.Now().UTC(),

			RepoPath:       app.Path,
			ComposeService: app.ComposeService,
		},
		subs: make(map[chan LogLine]struct{}),
		done: make(chan struct{}),
	}
	m.active = run
	m.mu.Unlock()

	go m.execute(ctx, app, run, onDone)
	return toSummary(run.snapshot()), nil
}

func (m *Manager) execute(parentCtx context.Context, app config.AppConfig, run *activeRun, onDone func(appID string)) {
	timeout := app.DeployTimeout()
	timeoutErr := fmt.Errorf("deploy exceeded its %d-minute timeout", timeout/time.Minute)
	ctx, cancel := context.WithDeadlineCause(parentCtx, run.rec.StartedAt.Add(timeout), timeoutErr)
	defer cancel()

	logf := func(format string, args ...any) {
		run.appendLine(fmt.Sprintf(format, args...))
	}

	logf("==> Starting deploy for %s (%s) at %s", app.Name, app.Type, app.Path)

	var deployErr error
	switch app.Type {
	case config.AppTypeStatic:
		deployErr = m.deployStatic(ctx, app, run)
	case config.AppTypeCompose:
		deployErr = m.deployCompose(ctx, app, run)
	default:
		deployErr = fmt.Errorf("unsupported app type %q", app.Type)
	}

	status := StatusSucceeded
	errMsg := ""
	if deployErr != nil {
		status = StatusFailed
		if context.Cause(ctx) == timeoutErr {
			deployErr = fmt.Errorf("%w: %w", timeoutErr, deployErr)
		}
		errMsg = deployErr.Error()
		logf("==> DEPLOY FAILED: %s", errMsg)
	} else {
		logf("==> DEPLOY SUCCEEDED")
	}

	finished := run.finish(status, errMsg)

	m.mu.Lock()
	m.active = nil
	m.prependHistoryLocked(finished)
	m.mu.Unlock()
	_ = m.saveHistory()

	if onDone != nil {
		onDone(app.ID)
	}
}

// incomingRef holds the fetched commit until it is safe to use. The status
// checks fetch too, so FETCH_HEAD can change at any time.
const incomingRef = "refs/berth/incoming"

// pullCode updates the project folder to the newest commit. Git ignores private
// files such as .env, and "git pull" replaces an ignored file without a warning
// if a new commit adds it. This function stops instead.
func pullCode(ctx context.Context, app config.AppConfig, run *activeRun) error {
	oldSHA, err := gitops.PreflightPull(ctx, app.Path, app.Branch)
	if err != nil {
		return err
	}
	run.mu.Lock()
	run.rec.OldSHA = shortSHA(oldSHA)
	run.mu.Unlock()
	run.appendLine(fmt.Sprintf("Current HEAD: %s (branch %s)", shortSHA(oldSHA), app.Branch))

	git := func(args ...string) error {
		if err := streamCommand(ctx, app.Path, gitops.Env(), run.appendLine, "git", args...); err != nil {
			return fmt.Errorf("git %s: %w", args[0], err)
		}
		return nil
	}
	if err := git("fetch", app.Remote, "+refs/heads/"+app.Branch+":"+incomingRef); err != nil {
		return err
	}
	had, err := gitops.HasFile(ctx, app.Path, oldSHA, ".env")
	if err != nil {
		return fmt.Errorf("check for .env: %w", err)
	}
	adds, err := gitops.HasFile(ctx, app.Path, incomingRef, ".env")
	if err != nil {
		return fmt.Errorf("check for .env: %w", err)
	}
	if adds && !had {
		return errors.New("the new commits contain a .env file. Berth changed nothing. Remove .env from the repo, push, and try again. If the file had real secrets, change them, because they stay in the Git history")
	}
	if had && !adds {
		return errors.New("the new commits remove .env from the repo, and Git would also delete it on the server. Berth changed nothing. On the server, copy .env to a safe place, run git pull, and put the file back")
	}
	if err := git("merge", "--ff-only", "--no-overwrite-ignore", incomingRef); err != nil {
		return err
	}

	if newSHA, err := gitops.CurrentSHA(ctx, app.Path); err == nil {
		run.mu.Lock()
		run.rec.NewSHA = shortSHA(newSHA)
		run.mu.Unlock()
		run.appendLine(fmt.Sprintf("Updated HEAD: %s", shortSHA(newSHA)))
	}
	return nil
}

func (m *Manager) deployStatic(ctx context.Context, app config.AppConfig, run *activeRun) error {
	if err := pullCode(ctx, app, run); err != nil {
		return err
	}

	if strings.TrimSpace(app.BuildCmd) != "" {
		shell, flag := "/bin/sh", "-c"
		if runtime.GOOS == "windows" {
			shell, flag = "cmd", "/C"
		}
		if err := streamCommand(ctx, app.Path, nil, run.appendLine, shell, flag, app.BuildCmd); err != nil {
			return fmt.Errorf("build_cmd: %w", err)
		}
	}

	if len(app.HealthURLs) > 0 {
		run.appendLine("==> Verifying HTTP health...")
		rep := health.Check(ctx, app)
		for _, h := range rep.HTTP {
			if h.OK {
				run.appendLine(fmt.Sprintf("  OK %s (%d, %dms)", h.URL, h.StatusCode, h.LatencyMS))
			} else {
				run.appendLine(fmt.Sprintf("  FAIL %s (%s)", h.URL, h.Error))
			}
		}
		if rep.Overall != health.OverallHealthy {
			return fmt.Errorf("post-deploy health check status is %s", rep.Overall)
		}
	}
	return nil
}

func (m *Manager) deployCompose(ctx context.Context, app config.AppConfig, run *activeRun) error {
	// Log RAM/swap snapshot before building on a small droplet.
	snap := sysinfo.Collect(ctx, "/")
	if snap.Memory.Available {
		run.appendLine(fmt.Sprintf("Host memory: %d/%d MB RAM used (%d MB avail) | %d/%d MB swap used",
			snap.Memory.MemUsedMB, snap.Memory.MemTotalMB, snap.Memory.MemAvailMB,
			snap.Memory.SwapUsedMB, snap.Memory.SwapTotalMB))
		if snap.LowMemoryWarn != "" {
			run.appendLine("WARNING: " + snap.LowMemoryWarn)
		}
	}

	if err := pullCode(ctx, app, run); err != nil {
		return err
	}

	// Validate compose config and .env before spending RAM on a build.
	configArgs := []string{"compose", "config", "--quiet"}
	if app.ComposeService != "" {
		configArgs = append(configArgs, app.ComposeService)
	}
	if err := runDocker(ctx, app.Path, run, configArgs...); err != nil {
		return err
	}

	// Build image (with nice -n 10 on Linux so live sites stay responsive).
	buildArgs := []string{"compose", "build"}
	if app.PullBaseImages {
		buildArgs = append(buildArgs, "--pull")
	}
	if app.ComposeService != "" {
		buildArgs = append(buildArgs, app.ComposeService)
	}
	if err := streamNiceCommand(ctx, app.Path, nil, docker.HideCompose(run.appendLine), "docker", buildArgs...); err != nil {
		return fmt.Errorf("docker compose build failed: %w", err)
	}

	// Recreate only the target service; never touch named volumes.
	upArgs := []string{"compose", "up", "-d", "--no-build"}
	if app.ComposeService != "" {
		upArgs = append(upArgs, app.ComposeService)
	}
	self, err := isSelf(ctx, app.Path, app.ComposeService)
	if err != nil {
		return err
	}
	if self {
		err = m.updateSelf(ctx, app.Path, run, upArgs)
	} else {
		err = runDocker(ctx, app.Path, run, upArgs...)
	}
	if err != nil {
		return err
	}

	// Post-deploy health verification loop (up to ~16s).
	run.appendLine("==> Verifying container and HTTP health...")
	var lastRep health.Report
	for attempt := 1; attempt <= 8; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(healthRetryDelay):
			}
		}
		lastRep = health.Check(ctx, app)
		if lastRep.Overall == health.OverallHealthy {
			break
		}
	}

	for _, c := range lastRep.Containers {
		run.appendLine(fmt.Sprintf("  Container %s: %s (%s)", c.Name, c.State, c.Status))
	}
	if lastRep.ContainerError != "" {
		run.appendLine("  Container check error: " + lastRep.ContainerError)
	}
	for _, h := range lastRep.HTTP {
		if h.OK {
			run.appendLine(fmt.Sprintf("  HTTP OK %s (%d, %dms)", h.URL, h.StatusCode, h.LatencyMS))
		} else {
			run.appendLine(fmt.Sprintf("  HTTP FAIL %s (%s)", h.URL, h.Error))
		}
	}

	if lastRep.Overall != health.OverallHealthy {
		// Do not save container logs here: an app can print its secrets when it stops.
		logArgs := []string{"compose", "logs", "--tail=30", "--no-color"}
		if app.ComposeService != "" {
			logArgs = append(logArgs, app.ComposeService)
		}
		run.appendLine("==> The app is not healthy. To read its logs, run this on the server:")
		run.appendLine("    " + docker.ServerCommand(app.Path, logArgs...))
		return fmt.Errorf("post-deploy health is %s", lastRep.Overall)
	}

	if m.cleanupCfg.AfterDeploy {
		run.appendLine("==> Running post-deploy Docker cleanup...")
		res := cleanup.Run(ctx, m.cleanupCfg, "post_deploy", run.appendLine)
		m.mu.Lock()
		resCopy := res
		m.lastCleanup = &resCopy
		m.mu.Unlock()
		if !res.Success {
			run.appendLine("WARNING: post-deploy cleanup had errors: " + res.Error)
		}
	}

	return nil
}

// runDocker runs a docker command whose output can contain secrets. The deploy
// log shows only the command itself.
func runDocker(ctx context.Context, dir string, run *activeRun, args ...string) error {
	run.appendLine("$ docker " + strings.Join(args, " "))
	_, err := docker.Output(ctx, dir, args...)
	return err
}

func streamNiceCommand(ctx context.Context, dir string, env []string, emit func(string), name string, args ...string) error {
	if runtime.GOOS == "linux" {
		if nicePath, err := exec.LookPath("nice"); err == nil {
			niceArgs := append([]string{"-n", "10", name}, args...)
			return streamCommand(ctx, dir, env, emit, nicePath, niceArgs...)
		}
	}
	return streamCommand(ctx, dir, env, emit, name, args...)
}

func streamCommand(ctx context.Context, dir string, env []string, emit func(string), name string, args ...string) error {
	emit("$ " + name + " " + strings.Join(args, " "))
	cmd := process.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return err
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer pr.Close()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
		for sc.Scan() {
			text := sc.Text()
			// Split progress updates that use carriage returns without newlines.
			for _, part := range strings.Split(text, "\r") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					emit(trimmed)
				}
			}
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	wg.Wait()
	return waitErr
}

func (m *Manager) nextID(prefix string) string {
	n := m.seq.Add(1)
	return fmt.Sprintf("%s-%s-%d", time.Now().UTC().Format("20060102-150405"), prefix, n)
}

func (m *Manager) prependHistoryLocked(rec Record) {
	m.history = append([]Record{rec}, m.history...)
	if len(m.history) > maxHistoryRecords {
		m.history = m.history[:maxHistoryRecords]
	}
}

func (m *Manager) historyPath() string {
	return filepath.Join(m.dataDir, "history.json")
}

func (m *Manager) loadHistory() {
	raw, err := os.ReadFile(m.historyPath())
	if err != nil {
		return
	}
	var records []Record
	if err := json.Unmarshal(raw, &records); err != nil {
		return
	}
	if len(records) > maxHistoryRecords {
		records = records[:maxHistoryRecords]
	}
	m.history = records
	if len(records) > 0 && records[0].Status == StatusRunning {
		rec := &records[0]
		finishInterrupted(rec, selfContainerID(), currentHead(rec.RepoPath), time.Now().UTC())
		_ = m.saveHistory()
	}
}

// saveHistory writes the history to disk, with any extra records first.
func (m *Manager) saveHistory(extra ...Record) error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.Lock()
	snapshot := append(extra, m.history...)
	m.mu.Unlock()

	raw, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.historyPath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.historyPath())
}

func toSummary(r Record) Summary {
	return Summary{
		ID:         r.ID,
		AppID:      r.AppID,
		AppName:    r.AppName,
		AppType:    r.AppType,
		Status:     r.Status,
		StartedAt:  r.StartedAt,
		FinishedAt: r.FinishedAt,
		DurationMS: r.DurationMS,
		OldSHA:     r.OldSHA,
		NewSHA:     r.NewSHA,
		Error:      r.Error,
		LogCount:   len(r.Logs),
	}
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
