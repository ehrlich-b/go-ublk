package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk"
)

var errFakeClose = errors.New("sentinel close failure")

type fakeLoopLifecycle struct {
	t            *testing.T
	signal       syscall.Signal
	closeErr     error
	closeStarted chan struct{}
}

func (d *fakeLoopLifecycle) Done() <-chan struct{} {
	// Main has installed its signal handlers before asking for Done.
	if err := syscall.Kill(os.Getpid(), d.signal); err != nil {
		d.t.Fatalf("send shutdown signal: %v", err)
	}
	return nil
}

func (d *fakeLoopLifecycle) Err() error { return nil }

func (d *fakeLoopLifecycle) Close() error {
	fmt.Println("fake Close")
	if d.closeStarted != nil {
		close(d.closeStarted)
		select {} // Keep Close pending until the subprocess exits.
	}
	return d.closeErr
}

func (d *fakeLoopLifecycle) Detach() error {
	fmt.Println("fake Detach")
	return nil
}

func fakeShutdown(t *testing.T, mode string) {
	t.Helper()
	fake := &fakeLoopLifecycle{t: t, signal: syscall.SIGTERM}
	createAndServe = func(_ context.Context, params ublk.DeviceParams, _ *ublk.Options) (*ublk.Device, error) {
		fmt.Printf("fake CreateAndServe recovery=%t\n", params.Recovery == ublk.RecoveryReissue)
		return &ublk.Device{Path: "fake-device"}, nil
	}
	lifecycleFor = func(*ublk.Device) deviceLifecycle { return fake }
	shutdownAfter = func(duration time.Duration) <-chan time.Time {
		if duration != 15*time.Second {
			t.Fatalf("shutdown timer duration = %v, want 15s", duration)
		}
		if fake.closeStarted == nil {
			return nil
		}
		<-fake.closeStarted
		fmt.Println("fake shutdown timer fired")
		fired := make(chan time.Time, 1)
		fired <- time.Now()
		return fired
	}
	switch mode {
	case "close-error":
		fake.closeErr = errFakeClose
	case "timeout":
		fake.closeStarted = make(chan struct{})
	case "clean-close":
	case "recovery-detach":
		fake.signal = syscall.SIGUSR2
	default:
		t.Fatalf("unknown fake shutdown mode %q", mode)
	}
}

func TestLoopMainShutdown(t *testing.T) {
	for _, tc := range []struct {
		name       string
		recovery   bool
		wantCode   int
		wantStderr string
	}{
		{name: "close-error", wantCode: 1, wantStderr: "error stopping device: " + errFakeClose.Error()},
		{name: "timeout", wantCode: 1, wantStderr: "cleanup timeout, forcing exit"},
		{name: "clean-close"},
		{name: "recovery-detach", recovery: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GO_UBLK_LOOP_SHUTDOWN", tc.name)
			t.Setenv("NOTIFY_SOCKET", "")
			args := []string{"-file", filepath.Join(t.TempDir(), "backing.bin"), "-size", "4096"}
			if tc.recovery {
				args = append(args, "-recovery")
			}
			stdout, stderr, code := runLoopMain(t, args...)
			t.Logf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			if code != tc.wantCode {
				t.Errorf("exit code = %d, want %d", code, tc.wantCode)
			}
			if (tc.wantStderr == "" && stderr != "") || !strings.Contains(stderr, tc.wantStderr) {
				t.Errorf("stderr = %q, want %q", stderr, tc.wantStderr)
			}
			counts := make(map[string]int)
			for _, line := range strings.Split(stdout, "\n") {
				counts[line]++
			}
			assertCount := func(line string, want int) {
				t.Helper()
				if got := counts[line]; got != want {
					t.Errorf("%q occurred %d times, want %d", line, got, want)
				}
			}
			assertCount(fmt.Sprintf("fake CreateAndServe recovery=%t", tc.recovery), 1)
			if tc.recovery {
				assertCount("fake Detach", 1)
				assertCount("fake Close", 0)
				assertCount("detached fake-device; start the new server to take it over", 1)
			} else {
				assertCount("fake Close", 1)
				assertCount("fake Detach", 0)
				assertCount("received shutdown signal", 1)
			}
			if tc.name == "clean-close" {
				assertCount("device stopped", 1)
			} else {
				assertCount("device stopped", 0)
			}
			if tc.name == "timeout" {
				assertCount("fake shutdown timer fired", 1)
			} else {
				assertCount("fake shutdown timer fired", 0)
			}
		})
	}
}
