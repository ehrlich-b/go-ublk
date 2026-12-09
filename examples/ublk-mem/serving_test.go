package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk"
)

const (
	waitMarker    = "TEST_SERVER_WAIT"
	finishMarker  = "TEST_DONE_CLOSED"
	closeMarker   = "TEST_CLOSE"
	servingCause  = "sentinel queue failure"
	teardownCause = "sentinel teardown failure"
)

type fakeMemoryDevice struct {
	scenario       string
	done           chan struct{}
	finishReported chan struct{}
}

func (d *fakeMemoryDevice) NumQueues() int        { return 1 }
func (d *fakeMemoryDevice) Done() <-chan struct{} { return d.done }

func (d *fakeMemoryDevice) Err() error {
	select {
	case <-d.done:
		if d.scenario == "device-ended" {
			return errors.New(servingCause)
		}
	default:
	}
	return nil
}

func (d *fakeMemoryDevice) Close() error {
	fmt.Fprintln(os.Stderr, closeMarker)
	switch d.scenario {
	case "device-ended":
		<-d.finishReported
	case "clean-signal":
		close(d.done)
	case "failed-close":
		return errors.New(teardownCause)
	case "timed-out-close":
		// Keep Done open and never return from Close.
		<-d.done
	}
	return nil
}

func TestMemoryServingProcess(t *testing.T) {
	scenario := os.Getenv("UBLK_MEM_SERVING_PROCESS")
	if scenario == "" {
		t.Skip("subprocess only")
	}
	device := &fakeMemoryDevice{scenario: scenario, done: make(chan struct{}), finishReported: make(chan struct{})}
	cleanupTimeout = 150 * time.Millisecond
	createAndServe = func(context.Context, ublk.DeviceParams, *ublk.Options) (memoryDevice, error) {
		go func() {
			buf := make([]byte, 64<<10)
			for {
				n := runtime.Stack(buf, true)
				// Observe main blocked in its initial wait on both revisions.
				// The parent has sent neither a signal nor a completion yet.
				for _, stack := range strings.Split(string(buf[:n]), "\n\n") {
					header, frames, _ := strings.Cut(stack, "\n")
					frame, source, _ := strings.Cut(frames, "\n")
					if (strings.Contains(header, "[select]") || strings.Contains(header, "[chan receive]")) &&
						strings.HasSuffix(frame, ".main()") && strings.Contains(frames, ".TestMemoryServingProcess(") {
						line, _, _ := strings.Cut(source, "\n")
						fmt.Fprintf(os.Stderr, "%s %s %s\n", waitMarker, header, strings.TrimSpace(line))
						if scenario == "device-ended" {
							var trigger [1]byte
							if _, err := io.ReadFull(os.Stdin, trigger[:]); err != nil {
								return
							}
							close(device.done)
							fmt.Fprintln(os.Stderr, finishMarker)
							close(device.finishReported)
						}
						return
					}
				}
				time.Sleep(time.Millisecond)
			}
		}()
		return memoryDevice{Path: "fake-block", CharPath: "fake-char", deviceLifecycle: device}, nil
	}
	os.Args = []string{"ublk-mem", "-size", "4096", "-minimal"}
	main()
}

type servingProcessOutput struct {
	log                bytes.Buffer
	waiting, finished  chan struct{}
	sawWait, sawFinish bool
}

func (o *servingProcessOutput) Write(p []byte) (int, error) {
	n, err := o.log.Write(p)
	if !o.sawWait && bytes.Contains(o.log.Bytes(), []byte(waitMarker)) {
		o.sawWait = true
		close(o.waiting)
	}
	if !o.sawFinish && bytes.Contains(o.log.Bytes(), []byte(finishMarker)) {
		o.sawFinish = true
		close(o.finished)
	}
	return n, err
}

func runMemoryServingProcess(t *testing.T, scenario string, baseline bool) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMemoryServingProcess$")
	cmd.Env = append(os.Environ(), "UBLK_MEM_SERVING_PROCESS="+scenario)
	output := &servingProcessOutput{waiting: make(chan struct{}), finished: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = output, output
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	awaitMarker := func(marker string, seen <-chan struct{}) {
		t.Helper()
		select {
		case <-seen:
		case err := <-exited:
			// The marker and exit may become ready in the same select.
			select {
			case <-seen:
				exited <- err
			default:
				t.Fatalf("exited before %s: %v\n%s", marker, err, output.log.String())
			}
		case <-ctx.Done():
			<-exited
			t.Fatalf("timed out waiting for %s\n%s", marker, output.log.String())
		}
	}
	awaitMarker(waitMarker, output.waiting)
	started := time.Now()
	if scenario == "device-ended" {
		if _, err := stdin.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		awaitMarker(finishMarker, output.finished)
	} else if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	killed := false
	if baseline {
		select {
		case err := <-exited:
			t.Fatalf("baseline exited on its own: %v\n%s", err, output.log.String())
		case <-time.After(350 * time.Millisecond):
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			killed = true
		}
	}
	err = <-exited
	log := output.log.String()
	status := cmd.ProcessState.Sys().(syscall.WaitStatus)
	t.Logf("%s: exit=%d signaled=%t signal=%v shutdown_signal_sent=%t harness_kill=%t close_calls=%d elapsed=%s\n%s",
		scenario, cmd.ProcessState.ExitCode(), status.Signaled(), status.Signal(), scenario != "device-ended", killed,
		strings.Count(log, closeMarker), time.Since(started).Round(time.Millisecond), log)
	if baseline {
		if !killed || status.Signal() != syscall.SIGKILL {
			t.Fatalf("expected a harness SIGKILL after the baseline wait, got %v", err)
		}
	} else if !status.Exited() || ctx.Err() != nil {
		t.Fatalf("expected the server to exit within the deadline, got %v", err)
	}
	return cmd.ProcessState.ExitCode(), log
}

func TestDeviceEnded(t *testing.T) {
	baseline := os.Getenv("UBLK_MEM_SERVING_BASELINE") == "1"
	code, log := runMemoryServingProcess(t, "device-ended", baseline)
	if baseline {
		if strings.Contains(log, closeMarker) || strings.Contains(log, servingCause) {
			t.Fatal("baseline unexpectedly reacted to Done")
		}
		return
	}
	if code != 1 || !strings.Contains(log, servingCause) || strings.Count(log, closeMarker) != 1 {
		t.Fatal("expected the serving failure, exit 1 and exactly one Close")
	}
}

func TestSignalShutdown(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		code     int
		want     string
	}{
		{"clean-signal", 0, "device stopped successfully"},
		{"failed-close", 1, teardownCause},
		{"timed-out-close", 1, "cleanup timeout after 150ms"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			code, log := runMemoryServingProcess(t, tc.scenario, false)
			if code != tc.code || !strings.Contains(log, tc.want) || strings.Count(log, closeMarker) != 1 {
				t.Fatalf("expected exit %d, diagnostic %q and exactly one Close", tc.code, tc.want)
			}
		})
	}
}
