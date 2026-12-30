package process

import (
	"context"
	"os/exec"
	"strconv"
)

func configureCancel(cmd *exec.Cmd) {
	kill := cmd.Cancel
	cmd.Cancel = func() error {
		ctx, cancel := context.WithTimeout(context.Background(), waitDelay)
		defer cancel()
		pid := strconv.Itoa(cmd.Process.Pid)
		if err := exec.CommandContext(ctx, "taskkill.exe", "/PID", pid, "/T", "/F").Run(); err != nil {
			return kill()
		}
		return nil
	}
}
