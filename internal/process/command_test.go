//go:build unix || windows

package process

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"
)

const childAddressEnv = "BERTH_TEST_PROCESS_CHILD_ADDRESS"
const childModeEnv = "BERTH_TEST_PROCESS_CHILD_MODE"

func TestCommandContextCancelsChild(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv(childAddressEnv, listener.Addr().String())
	t.Setenv(childModeEnv, "parent")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := CommandContext(ctx, os.Args[0], "-test.run=^TestCommandChild$")
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()

	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.AcceptTCP()
	if err != nil {
		t.Fatalf("wait for child process: %v", err)
	}
	defer conn.Close()
	cancel()

	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// Forced exit can close or reset the connection, depending on the OS.
	if _, err := conn.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("child process survived cancellation: %v", err)
	}
	select {
	case err := <-finished:
		if err == nil {
			t.Fatalf("canceled command succeeded with output %q", output.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled command did not return")
	}
}

func TestCommandChild(t *testing.T) {
	switch os.Getenv(childModeEnv) {
	case "parent":
		t.Setenv(childModeEnv, "child")
		cmd := exec.Command(os.Args[0], "-test.run=^TestCommandChild$")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	case "child":
		conn, err := net.DialTimeout("tcp4", os.Getenv(childAddressEnv), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		time.Sleep(15 * time.Second)
	}
}
