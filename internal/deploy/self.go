package deploy

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const selfUpdateContainer = "berth-self-update"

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
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("docker compose ps: %w", err)
	}
	return containsContainer(string(out), selfContainerID()), nil
}

// updateSelf runs "docker compose up" in a helper container. Compose stops the
// Berth container during the update, which would also kill a compose process
// inside it. When Berth is replaced, this function never returns.
func (m *Manager) updateSelf(ctx context.Context, dir string, run *activeRun, upArgs []string) error {
	self := selfContainerID()
	out, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.Image}}", self).Output()
	if err != nil {
		return fmt.Errorf("inspect own container: %w", err)
	}
	image := strings.TrimSpace(string(out))

	run.appendLine("==> Berth will now restart to finish its own update...")
	run.mu.Lock()
	run.rec.FromContainer = self
	run.mu.Unlock()
	if err := m.saveHistory(run.snapshot()); err != nil {
		return fmt.Errorf("save deploy record: %w", err)
	}

	args := []string{
		"run", "--rm", "--name", selfUpdateContainer,
		"--volumes-from", self, "-e", "HOME", "-w", dir,
		"--entrypoint", "docker", image,
	}
	return streamCommand(ctx, dir, nil, run.appendLine, "docker", append(args, upArgs...)...)
}

// finishInterrupted completes a self-update record left running by the
// previous Berth process. A new container ID means the update worked.
func finishInterrupted(rec *Record, self string, now time.Time) {
	if rec.Status != StatusRunning {
		return
	}
	text := "==> DEPLOY SUCCEEDED: new Berth container is running"
	rec.Status = StatusSucceeded
	if rec.FromContainer == self {
		rec.Status = StatusFailed
		rec.Error = "Berth restarted before the update finished"
		text = "==> DEPLOY FAILED: " + rec.Error
	}
	rec.FinishedAt = &now
	rec.DurationMS = now.Sub(rec.StartedAt).Milliseconds()
	rec.Logs = append(rec.Logs, LogLine{Seq: len(rec.Logs) + 1, Time: now, Text: text})
}
