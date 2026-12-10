package main

import (
	"bytes"
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestLoopMainHelperProcess is not a normal test: the parent re-executes this
// test binary with it, and it runs main with the arguments in the environment.
// That keeps the CLI's os.Exit/log.Fatalf paths testable without the test
// process itself exiting or touching /dev/ublk-control.
func TestLoopMainHelperProcess(t *testing.T) {
	if os.Getenv("GO_UBLK_LOOP_MAIN_HELPER") != "1" {
		t.Skip("helper process only")
	}
	var args []string
	if raw := os.Getenv("GO_UBLK_LOOP_MAIN_ARGS"); raw != "" {
		args = strings.Split(raw, "\x1f")
	}
	os.Args = append([]string{"ublk-loop"}, args...)
	if mode := os.Getenv("GO_UBLK_LOOP_SHUTDOWN"); mode != "" {
		fakeShutdown(t, mode)
	}
	main()
}

// runLoopMain runs the helper process and returns its output and exit code.
// It forwards the parent's coverage directory so the child's execution of
// main is included in the package's coverage report.
func runLoopMain(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()

	childArgs := []string{"-test.run=^TestLoopMainHelperProcess$"}
	if f := flag.Lookup("test.gocoverdir"); f != nil {
		if dir := f.Value.String(); dir != "" {
			childArgs = append(childArgs, "-test.gocoverdir="+dir)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], childArgs...)
	cmd.Env = append(os.Environ(),
		"GO_UBLK_LOOP_MAIN_HELPER=1",
		"GO_UBLK_LOOP_MAIN_ARGS="+strings.Join(args, "\x1f"),
	)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("main helper timed out (stdout %q, stderr %q)", outBuf.String(), errBuf.String())
	}
	if err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run main helper: %v (stderr %q)", err, errBuf.String())
		}
		code = exitErr.ExitCode()
	}
	return outBuf.String(), errBuf.String(), code
}

// TestLoopMainEarlyExit covers every CLI failure that is decided before the
// kernel device is created. None of these cases may open /dev/ublk-control:
// they fail while parsing flags, opening the backing file, reaping a bad
// device spec, or validating device parameters.
func TestLoopMainEarlyExit(t *testing.T) {
	dir := scratchDir(t)
	fifo := filepath.Join(dir, "backing.fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	for _, tc := range []struct {
		name       string
		args       []string
		wantCode   int
		wantStderr string
	}{
		{
			name:       "missingFile",
			wantCode:   2,
			wantStderr: "-file is required",
		},
		{
			name:       "invalidSize",
			args:       []string{"-file", filepath.Join(dir, "size.bin"), "-size", "not-a-size"},
			wantCode:   1,
			wantStderr: "invalid size",
		},
		{
			name:       "unopenableBackingFile",
			args:       []string{"-file", filepath.Join(dir, "missing-dir", "backing.bin")},
			wantCode:   1,
			wantStderr: "no such file or directory",
		},
		{
			name:       "cannotGrowFIFO",
			args:       []string{"-file", fifo, "-size", "4096"},
			wantCode:   1,
			wantStderr: "grow to 4096 bytes",
		},
		{
			name:       "invalidDeleteSpec",
			args:       []string{"-del", "device-one"},
			wantCode:   1,
			wantStderr: "invalid -del value",
		},
		{
			name:       "zeroQueueDepth",
			args:       []string{"-file", filepath.Join(dir, "depth.bin"), "-size", "1M", "-depth", "0"},
			wantCode:   1,
			wantStderr: "QueueDepth is 0",
		},
		{
			name:       "zeroQueueDepthRecovery",
			args:       []string{"-file", filepath.Join(dir, "recovery.bin"), "-size", "1M", "-depth", "0", "-recovery"},
			wantCode:   1,
			wantStderr: "QueueDepth is 0",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr, code := runLoopMain(t, tc.args...)
			if code != tc.wantCode {
				t.Errorf("exit code = %d, want %d (stderr %q)", code, tc.wantCode, stderr)
			}
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tc.wantStderr)
			}
		})
	}
}
