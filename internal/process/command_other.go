//go:build !unix && !windows

package process

import "os/exec"

func configureCancel(*exec.Cmd) {}
