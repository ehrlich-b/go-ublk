package ublk

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
)

const restartPatternDoc = "site/content/go-ublk/deployment.md"

// startServer and serveUntil are the code that restartPatternDoc tells users to
// copy; TestRestartPatternMatchesDoc compares the two.
func startServer(ctx context.Context, id uint32, params DeviceParams, opts *Options) (*Device, error) {
	info, err := GetDeviceInfo(id)
	switch {
	case err != nil: // no such device: first start
		return CreateAndServe(ctx, params, opts)
	case info.Features.Has(FeatureUserRecovery) && info.State != KernelStateDead:
		return Recover(ctx, id, params, opts) // crashed or detached predecessor
	}
	// Left by a server without recovery, or by one that died before starting
	// the device or after stopping it: nobody can take it over.
	if err := DeleteDevice(id); err != nil {
		return nil, err
	}
	return CreateAndServe(ctx, params, opts)
}

func serveUntil(stop <-chan os.Signal, dev *Device) error {
	select {
	case <-stop:
		return dev.Close() // an orderly stop deletes the device
	case <-dev.Done():
	}
	if err := dev.Err(); err != nil {
		// The kernel still has the disk and its I/O. Close would delete it;
		// let go of it and exit, so the next start recovers it.
		_ = dev.Detach()
		return err
	}
	return dev.Close()
}

func TestRestartPatternMatchesDoc(t *testing.T) {
	doc, err := os.ReadFile(restartPatternDoc)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile("restart_pattern_test.go")
	if err != nil {
		t.Fatal(err)
	}
	_, code, _ := strings.Cut(string(self), "\nfunc startServer(")
	code, _, _ = strings.Cut(code, "\nfunc TestRestartPatternMatchesDoc(")
	code = "func startServer(" + strings.TrimSpace(code)
	_, shown, _ := strings.Cut(string(doc), "```go\n")
	shown, _, _ = strings.Cut(shown, "```")
	if got := strings.TrimSpace(strings.ReplaceAll(shown, "ublk.", "")); got != code {
		t.Errorf("%s shows\n%s\nbut the tested code is\n%s", restartPatternDoc, got, code)
	}
}

// TestRestartPattern restarts a service built on that code after each way its
// predecessor can have ended.
func TestRestartPattern(t *testing.T) {
	stop := make(chan os.Signal) // never signalled
	for _, v := range kmodel.Versions {
		start := func(h *modelHost) *Device {
			h.t.Helper()
			p := modelParams(newGatedBackend(), RecoveryReissue)
			p.DeviceID = 0
			d, err := startServer(context.Background(), 0, p, nil)
			if err != nil {
				h.t.Fatalf("startServer: %v", err)
			}
			h.roundTrip(0)
			return d
		}
		finish := func(h *modelHost, d *Device) {
			h.t.Helper()
			signalled := make(chan os.Signal, 1)
			signalled <- os.Interrupt
			h.within("serveUntil after a signal", func() error { return serveUntil(signalled, d) })
			h.wantNoDevices()
		}
		t.Run(v.String()+"/killed before starting the device", func(t *testing.T) {
			h := newModelHost(t, v)
			server := h.me.Load()
			p := modelParams(newGatedBackend(), RecoveryReissue)
			p.DeviceID = 0
			if _, err := Create(p, nil); err != nil {
				t.Fatal(err)
			}
			server.Kill()
			h.become()
			finish(h, start(h))
		})
		t.Run(v.String()+"/killed", func(t *testing.T) {
			h := newModelHost(t, v)
			b := newGatedBackend()
			d, server := h.serve(b, RecoveryReissue)
			h.kill(server, d, b)
			finish(h, start(h))
		})
		t.Run(v.String()+"/failed", func(t *testing.T) {
			h := newModelHost(t, v)
			d := start(h)
			q := d.runners[0]
			q.Abandon() // the queue dies under the server
			ended := make(chan error, 1)
			go func() { ended <- serveUntil(stop, d) }()
			select {
			case err := <-ended:
				if err == nil {
					t.Error("serveUntil hid the failure")
				}
			case <-time.After(modelWait):
				t.Fatal("serveUntil did not notice the failure")
			}
			h.settle()
			h.wantState(0, "after the failure", KernelStateQuiesced)
			h.become()
			finish(h, start(h))
		})
	}
}
