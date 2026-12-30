package deploy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"berth/internal/config"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Tester", "-c", "user.email=test@example.com"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestDeployKeepsEnvFile checks that a deploy never replaces a private file.
func TestDeployKeepsEnvFile(t *testing.T) {
	const private = "PASSWORD=server\n"
	for _, tc := range []struct {
		name, commit, want string
		tracked, noFile    bool // .env before the deploy
		status             string
	}{
		{name: "normal commit", commit: "index.html", status: StatusSucceeded},
		{name: "commit adds .env", commit: ".env", status: StatusFailed, want: "contain a .env file"},
		{name: "commit adds .env, no file on server", commit: ".env", noFile: true, status: StatusFailed, want: "contain a .env file"},
		{name: "commit adds other private file", commit: ".env.api", status: StatusFailed, want: ".env.api"},
		{name: "repo already has .env", commit: ".env", tracked: true, status: StatusSucceeded},
		{name: "commit removes .env", tracked: true, status: StatusFailed, want: "remove .env from the repo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := newRepo(t)
			dev := filepath.Join(filepath.Dir(repo), "dev")
			git(t, filepath.Dir(repo), "clone", "-q", "origin.git", "dev")
			write(t, dev, ".gitignore", ".env*\n")
			git(t, dev, "add", ".gitignore")
			if tc.tracked {
				write(t, dev, ".env", "PORT=1\n")
				git(t, dev, "add", "-f", ".env")
			}
			git(t, dev, "commit", "-q", "-m", "v2")
			git(t, dev, "push", "-q")
			git(t, repo, "pull", "-q", "--ff-only", "origin", "main")
			if !tc.tracked && !tc.noFile {
				write(t, repo, ".env", private)
				write(t, repo, ".env.api", private)
			}

			if tc.commit == "" {
				git(t, dev, "rm", "-q", ".env")
			} else {
				write(t, dev, tc.commit, "FROM_COMMIT=1\n")
				git(t, dev, "add", "-f", tc.commit)
			}
			git(t, dev, "commit", "-q", "-m", "v3")
			git(t, dev, "push", "-q")

			m, err := NewManager(t.TempDir(), config.CleanupConfig{})
			if err != nil {
				t.Fatal(err)
			}
			app := config.AppConfig{ID: "api", Name: "API", Type: config.AppTypeStatic, Path: repo, Branch: "main", Remote: "origin"}
			done := make(chan struct{})
			sum, err := m.Start(context.Background(), app, func(string) { close(done) })
			if err != nil {
				t.Fatal(err)
			}
			<-done

			rec, _ := m.GetRecord(sum.ID)
			log := ""
			for _, l := range rec.Logs {
				log += l.Text + "\n"
			}
			t.Logf("deploy log:\n%s", log)
			if rec.Status != tc.status || !strings.Contains(log, tc.want) {
				t.Errorf("got status %s, want %s with %q", rec.Status, tc.status, tc.want)
			}
			if tc.commit == "" {
				if _, err := os.Stat(filepath.Join(repo, ".env")); err != nil {
					t.Errorf("the deploy deleted .env: %v", err)
				}
			}
			if !tc.tracked && !tc.noFile {
				for _, name := range []string{".env", ".env.api"} {
					if raw, _ := os.ReadFile(filepath.Join(repo, name)); string(raw) != private {
						t.Errorf("the deploy replaced %s with %q", name, raw)
					}
				}
			}
			if _, err := os.Stat(filepath.Join(repo, tc.commit)); tc.status == StatusSucceeded && err != nil {
				t.Errorf("the new commit is not on the server: %v", err)
			}
		})
	}
}

// A deploy or cleanup must not start while a file is saved.
func TestWhenIdle(t *testing.T) {
	m := &Manager{}
	if err := m.WhenIdle(func() error {
		if m.mu.TryLock() {
			t.Error("a deploy can start during the save")
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	m.active = &activeRun{}
	if err := m.WhenIdle(func() error { t.Error("the save ran during a deploy"); return nil }); !errors.Is(err, ErrBusy) {
		t.Errorf("got error %v, want ErrBusy", err)
	}
}
