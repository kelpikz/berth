package deploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"berth/internal/gitops"
)

// selfContainerID returns the short ID of the container Berth runs in.
// Docker uses it as the hostname. Outside Docker it matches no container.
func selfContainerID() string {
	host, _ := os.Hostname()
	return host
}

// containsContainer reports whether the full IDs in psOutput include shortID.
func containsContainer(psOutput, shortID string) bool {
	if len(shortID) < 12 {
		return false
	}
	for _, id := range strings.Fields(psOutput) {
		if strings.HasPrefix(id, shortID) {
			return true
		}
	}
	return false
}

// isSelf reports whether the compose project in dir runs this Berth container.
func isSelf(ctx context.Context, dir, service string) (bool, error) {
	args := []string{"compose", "ps", "-q"}
	if service != "" {
		args = append(args, service)
	}
	out, err := dockerOutput(ctx, dir, args...)
	if err != nil {
		return false, fmt.Errorf("docker compose ps: %w", err)
	}
	return containsContainer(out, selfContainerID()), nil
}

func dockerOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
			return "", errors.New(msg)
		}
	}
	return strings.TrimSpace(string(out)), err
}

// updateSelf runs "docker compose up" in a helper container. Compose stops the
// Berth container during the update, which would also kill a compose process
// inside it. When Berth is replaced, this function never returns.
func (m *Manager) updateSelf(ctx context.Context, dir string, run *activeRun, upArgs []string) error {
	self := selfContainerID()
	// Use the image name, not its ID: Docker can drop the old image after a build.
	image, err := dockerOutput(ctx, dir, "inspect", "-f", "{{.Config.Image}}", self)
	if err != nil {
		return fmt.Errorf("inspect own container: %w", err)
	}

	run.appendLine("==> Berth will now restart to finish its own update...")
	run.mu.Lock()
	run.rec.FromContainer = self
	run.rec.RepoPath = dir
	id := run.rec.ID
	run.mu.Unlock()
	if err := m.saveHistory(run.snapshot()); err != nil {
		return fmt.Errorf("save deploy record: %w", err)
	}

	// Without --sig-proxy=false, a signal to this process could stop the helper.
	args := []string{
		"run", "--rm", "--sig-proxy=false", "--name", "berth-self-update-" + id,
		"--volumes-from", self, "-e", "HOME", "-e", "DOCKER_CONFIG", "-w", dir,
		"--entrypoint", "docker", image,
	}
	return streamCommand(ctx, dir, nil, run.appendLine, "docker", append(args, upArgs...)...)
}

// currentHead returns the HEAD commit of the repo, or "" if it cannot be read.
func currentHead(repoPath string) string {
	if repoPath == "" {
		return ""
	}
	head, _ := gitops.CurrentSHA(context.Background(), repoPath)
	return head
}

// finishInterrupted completes a self-update record left running by the
// previous Berth process. The update worked if this is a new container and
// the repo is still at the deployed commit (it is not after a manual rollback).
func finishInterrupted(rec *Record, self, head string, now time.Time) {
	switch {
	case rec.FromContainer == "" || self == "" || rec.FromContainer == self:
		rec.Error = "Berth restarted before the update finished"
	case rec.NewSHA == "" || shortSHA(head) != rec.NewSHA:
		rec.Error = "Berth started from a different commit"
	}
	text := "==> DEPLOY SUCCEEDED: new Berth container is running"
	rec.Status = StatusSucceeded
	if rec.Error != "" {
		rec.Status = StatusFailed
		text = "==> DEPLOY FAILED: " + rec.Error
	}
	rec.FinishedAt = &now
	rec.DurationMS = now.Sub(rec.StartedAt).Milliseconds()
	rec.Logs = append(rec.Logs, LogLine{Seq: len(rec.Logs) + 1, Time: now, Text: text})
}
