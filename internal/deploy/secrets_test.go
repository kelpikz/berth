package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"berth/internal/config"
	"berth/internal/docker"
	"berth/internal/health"
)

const fakeSecret = "FAKE_SECRET_123"

// TestMain lets a copy of the test binary act as a "docker" that prints a secret.
func TestMain(m *testing.M) {
	if mode := os.Getenv("BERTH_FAKE_DOCKER"); mode != "" {
		fakeDocker(mode, strings.Join(os.Args[1:], " "))
	}
	// Lets git use the test folders.
	os.Setenv("GIT_CONFIG_COUNT", "1")
	os.Setenv("GIT_CONFIG_KEY_0", "safe.directory")
	os.Setenv("GIT_CONFIG_VALUE_0", "*")
	os.Exit(m.Run())
}

// fakeDocker fails on the command that starts with mode.
func fakeDocker(mode, args string) {
	if mode == "compose pull" {
		fmt.Fprintln(os.Stderr, "cannot pull image "+fakeSecret)
		os.Exit(1)
	}
	if mode != "crash" && strings.HasPrefix(args, mode) {
		fmt.Fprintf(os.Stderr, "failed to read /srv/api/.env: line 3: unterminated quoted value \"%s\n", fakeSecret)
		os.Exit(1)
	}
	switch {
	case strings.HasPrefix(args, "compose build"):
		fmt.Fprintf(os.Stderr, "time=\"2026-12-30T00:00:00Z\" level=warning msg=\"The \\\"%s\\\" variable is not set.\"\n", fakeSecret)
		fmt.Println("build step 1")
	case strings.HasPrefix(args, "compose logs"):
		fmt.Println("panic: bad password " + fakeSecret)
	case strings.HasPrefix(args, "compose ps --all"):
		state := "running"
		if mode == "crash" {
			state = "exited"
		}
		fmt.Printf("{\"Name\":\"api-1\",\"Service\":\"api\",\"State\":%q,\"Status\":\"test\"}\n", state)
	case strings.HasPrefix(args, "inspect"):
		fmt.Println("berth:local")
	}
	os.Exit(0)
}

// installFakeDocker puts the fake first in PATH. BERTH_FAKE_DOCKER sets its mode.
func installFakeDocker(t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	name := "docker"
	if runtime.GOOS == "windows" {
		name = "docker.exe"
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func newRepo(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	repo := filepath.Join(base, "api")
	for _, args := range [][]string{
		{"init", "-q", "--bare", "--initial-branch=main", "origin.git"},
		{"clone", "-q", "origin.git", "api"},
		{"-C", "api", "-c", "user.name=Tester", "-c", "user.email=test@example.com", "commit", "-q", "--allow-empty", "-m", "v1"},
		{"-C", "api", "push", "-q", "-u", "origin", "HEAD:main"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = base
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return repo
}

func TestDeployHidesSecrets(t *testing.T) {
	old := healthRetryDelay
	healthRetryDelay = time.Millisecond
	t.Cleanup(func() { healthRetryDelay = old })

	repo := newRepo(t)
	installFakeDocker(t)
	const envLine = "near line 3 of .env"
	for _, tc := range []struct{ mode, status, want string }{
		{"none", StatusSucceeded, "WARNING: Berth hid a Compose message"},
		{"compose config", StatusFailed, envLine},
		{"compose ps -q", StatusFailed, envLine},
		{"compose up", StatusFailed, envLine},
		{"compose ps --all", StatusFailed, envLine},
		{"crash", StatusFailed, "docker compose logs --tail=30 --no-color api"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("BERTH_FAKE_DOCKER", tc.mode)
			dataDir := t.TempDir()
			m, err := NewManager(dataDir, config.CleanupConfig{})
			if err != nil {
				t.Fatal(err)
			}
			app := config.AppConfig{ID: "api", Name: "API", Type: config.AppTypeCompose, Path: repo, Branch: "main", Remote: "origin", ComposeService: "api"}
			done := make(chan struct{})
			sum, err := m.Start(context.Background(), app, func(string) { close(done) })
			if err != nil {
				t.Fatal(err)
			}
			<-done

			rec, _ := m.GetRecord(sum.ID)
			if rec.Status != tc.status {
				t.Errorf("got status %s, want %s", rec.Status, tc.status)
			}
			log := ""
			for _, l := range rec.Logs {
				log += l.Text + "\n"
			}
			if !strings.Contains(log, tc.want) {
				t.Errorf("log does not contain %q:\n%s", tc.want, log)
			}
			state, _ := json.Marshal([]any{rec, m.History(), health.Check(context.Background(), app)})
			saved, err := os.ReadFile(filepath.Join(dataDir, "history.json"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(state)+string(saved), fakeSecret) {
				t.Errorf("the secret leaked:\n%s", log)
			}
		})
	}
}

func TestSelfUpdateHidesSecrets(t *testing.T) {
	installFakeDocker(t)
	t.Setenv("BERTH_FAKE_DOCKER", "run ")
	dataDir := t.TempDir()
	m, err := NewManager(dataDir, config.CleanupConfig{})
	if err != nil {
		t.Fatal(err)
	}
	run := &activeRun{rec: Record{ID: "x"}}
	err = m.updateSelf(context.Background(), t.TempDir(), run, []string{"compose", "up", "-d"})
	if err == nil || !strings.Contains(err.Error(), "near line 3 of .env") {
		t.Fatalf("got error %v", err)
	}
	// The user must run the real command, not the helper container.
	if !strings.HasSuffix(err.Error(), "&& docker compose up -d") || strings.Contains(err.Error(), "berth-self-update") {
		t.Errorf("wrong command in error: %v", err)
	}
	saved, _ := os.ReadFile(filepath.Join(dataDir, "history.json"))
	if raw, _ := json.Marshal(run.snapshot()); strings.Contains(err.Error()+string(raw)+string(saved), fakeSecret) {
		t.Errorf("the secret leaked: %v", err)
	}
}

func TestDockerErrors(t *testing.T) {
	installFakeDocker(t)
	t.Setenv("BERTH_FAKE_DOCKER", "compose pull")
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	check := func(name string, ctx context.Context, want string) {
		t.Helper()
		_, err := docker.Output(ctx, t.TempDir(), "compose", "pull")
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), fakeSecret) {
			t.Errorf("%s: got error %v, want %q", name, err, want)
		}
	}
	check("unknown error", context.Background(), "docker compose pull failed. Berth hides the details")
	check("canceled", canceled, "did not finish")
	t.Setenv("PATH", "")
	check("no docker", context.Background(), "executable file not found")
}
