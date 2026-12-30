package gitops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"berth/internal/process"
)

const (
	StateInSync         = "in_sync"
	StateBehind         = "behind"
	StateAhead          = "ahead"
	StateDiverged       = "diverged"
	StateBranchMismatch = "branch_mismatch"
	StateDirty          = "dirty"
	StateError          = "error"
)

type Commit struct {
	SHA      string `json:"sha"`
	ShortSHA string `json:"short_sha"`
	Subject  string `json:"subject"`
	Date     string `json:"date"`
	Author   string `json:"author"`
}

type SyncStatus struct {
	State          string    `json:"state"`
	CurrentBranch  string    `json:"current_branch"`
	TargetBranch   string    `json:"target_branch"`
	LocalCommit    *Commit   `json:"local_commit,omitempty"`
	RemoteSHA      string    `json:"remote_sha,omitempty"`
	RemoteShortSHA string    `json:"remote_short_sha,omitempty"`
	Behind         int       `json:"behind"`
	Ahead          int       `json:"ahead"`
	Dirty          bool      `json:"dirty"`
	DirtyFiles     []string  `json:"dirty_files,omitempty"`
	PendingCommits []Commit  `json:"pending_commits,omitempty"`
	CheckedAt      time.Time `json:"checked_at"`
	Error          string    `json:"error,omitempty"`
}

// Check inspects a local git repository and compares it against its remote branch.
// It uses `git ls-remote` first so an up-to-date repo does not trigger `git fetch`.
func Check(ctx context.Context, repoPath, remote, branch string) SyncStatus {
	status := SyncStatus{
		State:        StateError,
		TargetBranch: branch,
		CheckedAt:    time.Now().UTC(),
	}

	if _, err := os.Stat(repoPath); err != nil {
		status.Error = fmt.Sprintf("repo path unavailable: %v", err)
		return status
	}

	currBranch, err := runGit(ctx, repoPath, 10*time.Second, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		status.Error = fmt.Sprintf("read local branch: %v", err)
		return status
	}
	status.CurrentBranch = strings.TrimSpace(currBranch)

	localLine, err := runGit(ctx, repoPath, 10*time.Second, "log", "-1", "--format=%H\x1f%h\x1f%s\x1f%cI\x1f%an")
	if err != nil {
		status.Error = fmt.Sprintf("read local commit: %v", err)
		return status
	}
	if c := parseCommitLine(localLine); c != nil {
		status.LocalCommit = c
	}

	porcelain, err := runGit(ctx, repoPath, 10*time.Second, "status", "--porcelain")
	if err != nil {
		status.Error = fmt.Sprintf("check git status: %v", err)
		return status
	}
	for _, line := range strings.Split(porcelain, "\n") {
		if strings.TrimSpace(line) != "" {
			status.Dirty = true
			if len(status.DirtyFiles) < 10 {
				status.DirtyFiles = append(status.DirtyFiles, strings.TrimSpace(line))
			}
		}
	}

	// Cheap remote check: ls-remote avoids downloading packfiles when already in sync.
	ref := "refs/heads/" + branch
	lsOut, err := runGit(ctx, repoPath, 20*time.Second, "ls-remote", remote, ref)
	if err != nil {
		status.Error = fmt.Sprintf("ls-remote %s %s: %v", remote, branch, err)
		return status
	}
	remoteSHA := parseLSRemoteSHA(lsOut)
	if remoteSHA == "" {
		status.Error = fmt.Sprintf("remote branch %s/%s not found", remote, branch)
		return status
	}
	status.RemoteSHA = remoteSHA
	status.RemoteShortSHA = shortSHA(remoteSHA)

	if status.CurrentBranch != branch {
		status.State = StateBranchMismatch
		status.Error = fmt.Sprintf("checked out on %q, expected %q", status.CurrentBranch, branch)
		return status
	}

	localSHA := ""
	if status.LocalCommit != nil {
		localSHA = status.LocalCommit.SHA
	}

	if localSHA == remoteSHA {
		if status.Dirty {
			status.State = StateDirty
		} else {
			status.State = StateInSync
		}
		return status
	}

	// Remote differs from local HEAD: fetch just this branch to inspect pending commits.
	if _, err := runGit(ctx, repoPath, 45*time.Second, "fetch", "--no-tags", remote, branch); err != nil {
		status.Error = fmt.Sprintf("git fetch %s %s: %v", remote, branch, err)
		return status
	}

	countsOut, err := runGit(ctx, repoPath, 10*time.Second, "rev-list", "--left-right", "--count", "HEAD...FETCH_HEAD")
	if err != nil {
		status.Error = fmt.Sprintf("compare HEAD and FETCH_HEAD: %v", err)
		return status
	}
	ahead, behind := parseAheadBehind(countsOut)
	status.Ahead = ahead
	status.Behind = behind

	if behind > 0 {
		logOut, err := runGit(ctx, repoPath, 10*time.Second, "log", "-n", "20", "--format=%H\x1f%h\x1f%s\x1f%cI\x1f%an", "HEAD..FETCH_HEAD")
		if err == nil {
			for _, line := range strings.Split(logOut, "\n") {
				if c := parseCommitLine(line); c != nil {
					status.PendingCommits = append(status.PendingCommits, *c)
				}
			}
		}
	}

	switch {
	case status.Dirty:
		status.State = StateDirty
	case behind > 0 && ahead > 0:
		status.State = StateDiverged
	case behind > 0:
		status.State = StateBehind
	case ahead > 0:
		status.State = StateAhead
	default:
		status.State = StateInSync
	}
	return status
}

// CommitAt returns the commit that was checked out in the repo at time t, or
// nil if it is unknown. It reads the local reflog itself, because HEAD@{time}
// returns a wrong commit when the reflog does not go back that far.
func CommitAt(ctx context.Context, repoPath string, t time.Time) *Commit {
	out, err := runGit(ctx, repoPath, 10*time.Second, "log", "-g", "--date=unix", "--format=%gd %H\x1f%h\x1f%s\x1f%cI\x1f%an", "HEAD")
	if err != nil {
		return nil
	}
	// Lines are newest first: "HEAD@{<unix time>} <commit>".
	for _, line := range strings.Split(out, "\n") {
		ref, commit, _ := strings.Cut(line, " ")
		sec, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(ref, "HEAD@{"), "}"), 10, 64)
		if err == nil && sec <= t.Unix() {
			return parseCommitLine(commit)
		}
	}
	return nil
}

// PreflightPull checks that the repo is on the target branch and has no tracked modifications.
func PreflightPull(ctx context.Context, repoPath, branch string) (string, error) {
	currBranch, err := runGit(ctx, repoPath, 10*time.Second, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read current branch: %w", err)
	}
	currBranch = strings.TrimSpace(currBranch)
	if currBranch != branch {
		return "", fmt.Errorf("repo is on branch %q, refusing to pull %q", currBranch, branch)
	}

	porcelain, err := runGit(ctx, repoPath, 10*time.Second, "status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("check git status: %w", err)
	}
	if strings.TrimSpace(porcelain) != "" {
		return "", fmt.Errorf("working tree has uncommitted changes; commit or stash on server first")
	}

	sha, err := runGit(ctx, repoPath, 10*time.Second, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read HEAD SHA: %w", err)
	}
	return strings.TrimSpace(sha), nil
}

// CurrentSHA returns the current HEAD commit SHA.
func CurrentSHA(ctx context.Context, repoPath string) (string, error) {
	out, err := runGit(ctx, repoPath, 10*time.Second, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// HasFile reports whether commit rev contains name in the project folder.
func HasFile(ctx context.Context, repoPath, rev, name string) (bool, error) {
	out, err := runGit(ctx, repoPath, 10*time.Second, "ls-tree", "--name-only", rev, "--", name)
	return strings.TrimSpace(out) != "", err
}

// Ignores reports whether Git ignores name in the project folder. It is false
// for a file that Git tracks.
func Ignores(ctx context.Context, repoPath, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "check-ignore", "-q", "--", name)
	cmd.Dir = repoPath
	cmd.Env = Env()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return true, nil
}

// GitDir returns the path of the repo's .git folder.
func GitDir(ctx context.Context, repoPath string) (string, error) {
	out, err := runGit(ctx, repoPath, 10*time.Second, "rev-parse", "--absolute-git-dir")
	return strings.TrimSpace(out), err
}

// Env returns environment variables that keep git non-interactive.
func Env() []string {
	env := os.Environ()
	env = append(env, "GIT_TERMINAL_PROMPT=0")
	return env
}

func runGit(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := process.CommandContext(cctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = Env()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s", msg)
	}
	return stdout.String(), nil
}

func parseLSRemoteSHA(out string) string {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 1 && len(fields[0]) >= 7 {
			return fields[0]
		}
	}
	return ""
}

func parseAheadBehind(out string) (int, int) {
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return 0, 0
	}
	ahead, _ := strconv.Atoi(fields[0])
	behind, _ := strconv.Atoi(fields[1])
	return ahead, behind
}

func parseCommitLine(line string) *Commit {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil
	}
	parts := strings.Split(line, "\x1f")
	if len(parts) < 5 {
		return nil
	}
	return &Commit{
		SHA:      parts[0],
		ShortSHA: parts[1],
		Subject:  parts[2],
		Date:     parts[3],
		Author:   parts[4],
	}
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
