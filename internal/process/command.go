package process

import (
	"context"
	"os/exec"
	"time"
)

const waitDelay = 2 * time.Second

// CommandContext runs a deploy command and cancels its child processes where
// supported. WaitDelay bounds the wait for pipes a detached child inherits.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = waitDelay
	configureCancel(cmd)
	return cmd
}
