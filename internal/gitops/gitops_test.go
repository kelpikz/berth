package gitops

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func mustRun(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v failed: %v\n%s", name, args, err, string(out))
	}
}

func setupTestRepos(t *testing.T) (originDir, serverDir, devDir string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "safe.directory")
	t.Setenv("GIT_CONFIG_VALUE_0", "*")

	base := t.TempDir()
	originDir = filepath.Join(base, "origin.git")
	devDir = filepath.Join(base, "dev")
	serverDir = filepath.Join(base, "server")

	mustRun(t, base, "git", "init", "--bare", "--initial-branch=main", originDir)
	mustRun(t, base, "git", "clone", originDir, devDir)
	if err := os.WriteFile(filepath.Join(devDir, "index.html"), []byte("<h1>v1</h1>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, devDir, "git", "add", "index.html")
	mustRun(t, devDir, "git", "commit", "-m", "initial version")
	mustRun(t, devDir, "git", "push", "-u", "origin", "main")

	mustRun(t, base, "git", "clone", "--branch", "main", originDir, serverDir)
	return originDir, serverDir, devDir
}

func TestCheckSyncAndGuards(t *testing.T) {
	_, serverDir, devDir := setupTestRepos(t)
	ctx := context.Background()

	// 1. Initially in sync.
	st := Check(ctx, serverDir, "origin", "main")
	if st.State != StateInSync || st.Behind != 0 {
		t.Fatalf("expected in_sync, got %+v", st)
	}

	// 2. Push two commits from dev repo.
	if err := os.WriteFile(filepath.Join(devDir, "index.html"), []byte("<h1>v2</h1>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, devDir, "git", "commit", "-am", "update hero copy")
	if err := os.WriteFile(filepath.Join(devDir, "about.html"), []byte("<p>about</p>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, devDir, "git", "add", "about.html")
	mustRun(t, devDir, "git", "commit", "-m", "add about page")
	mustRun(t, devDir, "git", "push", "origin", "main")

	st = Check(ctx, serverDir, "origin", "main")
	if st.State != StateBehind || st.Behind != 2 {
		t.Fatalf("expected behind=2, got %+v", st)
	}
	if len(st.PendingCommits) != 2 || st.PendingCommits[0].Subject != "add about page" {
		t.Fatalf("unexpected pending commits: %+v", st.PendingCommits)
	}

	// 3. Dirty working tree blocks preflight pull.
	if err := os.WriteFile(filepath.Join(serverDir, "index.html"), []byte("local edit"), 0o644); err != nil {
		t.Fatal(err)
	}
	st = Check(ctx, serverDir, "origin", "main")
	if st.State != StateDirty || !st.Dirty {
		t.Fatalf("expected dirty state, got %+v", st)
	}
	if _, err := PreflightPull(ctx, serverDir, "main"); err == nil {
		t.Fatal("expected PreflightPull to fail on dirty tree")
	}

	// Restore clean state, then switch branch to test mismatch guard.
	mustRun(t, serverDir, "git", "checkout", "--", "index.html")
	mustRun(t, serverDir, "git", "checkout", "-b", "experiment")
	st = Check(ctx, serverDir, "origin", "main")
	if st.State != StateBranchMismatch {
		t.Fatalf("expected branch_mismatch, got %+v", st)
	}
	if _, err := PreflightPull(ctx, serverDir, "main"); err == nil {
		t.Fatal("expected PreflightPull to fail on branch mismatch")
	}
}

func TestCommitAt(t *testing.T) {
	_, serverDir, devDir := setupTestRepos(t)
	ctx := context.Background()
	mustRun(t, devDir, "git", "commit", "--allow-empty", "-m", "second version")
	mustRun(t, devDir, "git", "push", "origin", "main")

	// Git uses this date for the reflog entry of the pull.
	pulled := time.Now().Add(time.Hour).Truncate(time.Second)
	t.Setenv("GIT_COMMITTER_DATE", pulled.Format(time.RFC3339))
	mustRun(t, serverDir, "git", "pull", "--ff-only", "origin", "main")

	for when, want := range map[time.Time]string{
		pulled.Add(-time.Second): "initial version",
		pulled:                   "second version",
		pulled.Add(time.Minute):  "second version",
	} {
		if c := CommitAt(ctx, serverDir, when); c == nil || c.Subject != want {
			t.Errorf("CommitAt(%s) = %+v, want %q", when, c, want)
		}
	}
	if c := CommitAt(ctx, serverDir, pulled.Add(-24*time.Hour)); c != nil {
		t.Errorf("CommitAt before the clone = %+v, want nil", c)
	}
	if c := CommitAt(ctx, t.TempDir(), pulled); c != nil {
		t.Errorf("CommitAt outside a repo = %+v, want nil", c)
	}
}
