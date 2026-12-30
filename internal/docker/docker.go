// Package docker runs docker commands and keeps their raw errors private.
// Compose errors and warnings can contain secrets from the .env file.
package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"berth/internal/process"
)

var (
	// envErrorRe matches a Compose error about an env file. Some have no line number.
	envErrorRe = regexp.MustCompile(`(?m)^failed to read ((?:/|[A-Za-z]:\\).+?): (?:line (\d+):)?`)
	// warningRe matches the warning formats of different Compose versions.
	warningRe = regexp.MustCompile(`^(\x1b\[[0-9;]*m)*(time=.* level=|WARN(\x1b\[[0-9;]*m)*\[\d+\]|WARNING: The .* variable is not set)`)
	// safeArgRe matches arguments that need no quotes in a shell.
	safeArgRe = regexp.MustCompile(`^[A-Za-z0-9._/:=-]+$`)
)

// Output runs "docker <args>" in dir and returns its standard output.
func Output(ctx context.Context, dir string, args ...string) (string, error) {
	return OutputFor(ctx, dir, args, args)
}

// OutputFor is Output for a command that wraps another one. The error message
// tells the user to run "docker <show>" instead of the full command.
func OutputFor(ctx context.Context, dir string, args, show []string) (string, error) {
	cmd := process.CommandContext(ctx, "docker", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return strings.TrimSpace(stdout.String()), nil
	}

	name := "docker " + strings.Join(show, " ")
	if ctx.Err() != nil {
		return "", fmt.Errorf("%s did not finish: %w", name, ctx.Err())
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return "", err // Docker did not start, so there is no output to hide.
	}
	where := ""
	if m := envErrorRe.FindStringSubmatch(stderr.String()); m != nil {
		where = " in " + filepath.Base(m[1])
		if m[2] != "" {
			where = " near line " + m[2] + " of " + filepath.Base(m[1])
		}
	}
	return "", fmt.Errorf("%s failed%s. Berth hides the details because they can contain secrets. To see them, run this on the server: %s",
		name, where, ServerCommand(dir, show...))
}

// ServerCommand returns the command that a user can run on the server.
func ServerCommand(dir string, args ...string) string {
	cmd := "cd " + quote(dir) + " && docker"
	for _, arg := range args {
		if !safeArgRe.MatchString(arg) {
			arg = quote(arg)
		}
		cmd += " " + arg
	}
	return cmd
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// HideCompose wraps emit and removes Compose's own warnings and env file errors
// from build output. A "$" in a password makes Compose print the text after it
// as the name of a missing variable. An env file error can contain a carriage
// return, which splits it in two, so everything after it is also removed.
func HideCompose(emit func(string)) func(string) {
	told, stopped := false, false
	return func(line string) {
		stopped = stopped || envErrorRe.MatchString(line)
		if !stopped && !warningRe.MatchString(line) {
			emit(line)
			return
		}
		if !told {
			told = true
			emit("WARNING: Berth hid a Compose message because it can contain secrets. If a value in .env contains $, put the value in single quotes.")
		}
	}
}
