package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk"
)

// captureLog runs fn with the standard logger redirected to a buffer and
// returns everything it wrote. The logger is restored before captureLog
// returns, so a failing subtest cannot leak its buffer into another one.
func captureLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	oldOut := log.Writer()
	oldFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()
	fn()
	return buf.String()
}

func TestStderrLoggerVerbosity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		verbose bool
	}{
		{"quiet", false},
		{"verbose", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := captureLog(t, func() {
				l := stderrLogger{verbose: tc.verbose}
				l.Printf("printf %d", 7)
				l.Debugf("debug %d", 9)
			})
			if !strings.Contains(got, "printf 7") {
				t.Errorf("Printf output = %q, want it to contain %q", got, "printf 7")
			}
			hasDebug := strings.Contains(got, "debug 9")
			if hasDebug != tc.verbose {
				t.Errorf("Debugf output = %q, debug present=%v, want %v", got, hasDebug, tc.verbose)
			}
		})
	}
}

func TestReapDevicesRejectsInvalidSpec(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec string
	}{
		{"empty", ""},
		{"notANumber", "device-one"},
		{"negative", "-1"},
		{"fractional", "1.5"},
		{"hex", "0x10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := reapDevices(tc.spec)
			if err == nil {
				t.Fatalf("reapDevices(%q) = nil, want an invalid-spec error", tc.spec)
			}
			if !strings.Contains(err.Error(), "invalid -del value") {
				t.Errorf("reapDevices(%q) error = %q, want an invalid -del value error", tc.spec, err)
			}
		})
	}
}

func TestSDNotify(t *testing.T) {
	t.Run("disabledOutsideSystemd", func(t *testing.T) {
		t.Setenv("NOTIFY_SOCKET", "")
		if got := captureLog(t, func() { sdNotify("READY=1") }); got != "" {
			t.Errorf("sdNotify without NOTIFY_SOCKET logged %q, want no output", got)
		}
	})

	t.Run("filesystemSocket", func(t *testing.T) {
		path := filepath.Join(scratchDir(t), "notify.sock")
		conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
		if err != nil {
			t.Fatalf("listen unixgram: %v", err)
		}
		defer func() { _ = conn.Close() }()

		t.Setenv("NOTIFY_SOCKET", path)
		if got := captureLog(t, func() { sdNotify("READY=1") }); got != "" {
			t.Errorf("sdNotify to a live socket logged %q, want no output", got)
		}
		if got := readDatagram(t, conn); got != "READY=1" {
			t.Errorf("sdNotify delivered %q, want %q", got, "READY=1")
		}
	})

	t.Run("abstractSocket", func(t *testing.T) {
		name := fmt.Sprintf("@ublk-loop-notify-%d", os.Getpid())
		conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: name, Net: "unixgram"})
		if err != nil {
			t.Fatalf("listen abstract unixgram: %v", err)
		}
		defer func() { _ = conn.Close() }()

		t.Setenv("NOTIFY_SOCKET", name)
		if got := captureLog(t, func() { sdNotify("STOPPING=1") }); got != "" {
			t.Errorf("sdNotify to an abstract socket logged %q, want no output", got)
		}
		if got := readDatagram(t, conn); got != "STOPPING=1" {
			t.Errorf("sdNotify delivered %q, want %q", got, "STOPPING=1")
		}
	})

	t.Run("missingSocket", func(t *testing.T) {
		path := filepath.Join(scratchDir(t), "absent.sock")
		t.Setenv("NOTIFY_SOCKET", path)
		got := captureLog(t, func() { sdNotify("READY=1") })
		if !strings.Contains(got, "sd_notify READY=1") {
			t.Errorf("sdNotify failure logged %q, want an sd_notify error", got)
		}
	})
}

func readDatagram(t *testing.T, conn *net.UnixConn) string {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	buf := make([]byte, 64)
	n, _, err := conn.ReadFromUnix(buf)
	if err != nil {
		t.Fatalf("read sd_notify datagram: %v", err)
	}
	return string(buf[:n])
}

// TestRecoverOrCreateValidationFailure exercises the no-device branch of
// recoverOrCreate: with a negative ID it asks ublk to create the device, and
// parameter validation must reject the empty configuration before any control
// device is opened.
func TestRecoverOrCreateValidationFailure(t *testing.T) {
	device, err := recoverOrCreate(context.Background(), -1, ublk.DeviceParams{}, nil)
	if err == nil {
		t.Fatalf("recoverOrCreate with empty params = (%v, nil), want an error", device)
	}
	if device != nil {
		t.Errorf("recoverOrCreate returned device %v alongside error %v", device, err)
	}
	if !strings.Contains(err.Error(), "Backend is nil") {
		t.Errorf("recoverOrCreate error = %q, want a Backend validation error", err)
	}
}

// A server killed between ADD_DEV and START_DEV, or between STOP_DEV and
// DEL_DEV, leaves a dead device behind. The kernel never lets one be recovered
// (docs/KERNEL-MODEL.md), so it has to be deleted and created again.
func TestRecoverOrCreateByKernelState(t *testing.T) {
	for _, tc := range []struct {
		state    ublk.KernelDeviceState
		features ublk.Features
		want     string
	}{
		{ublk.KernelStateDead, ublk.FeatureUserRecovery, "delete create"},
		{ublk.KernelStateLive, ublk.FeatureUserRecovery, "recover"}, // server gone, not yet noticed
		{ublk.KernelStateQuiesced, ublk.FeatureUserRecovery, "recover"},
		{ublk.KernelStateFailIO, ublk.FeatureUserRecovery, "recover"},
		{ublk.KernelStateDead, 0, "delete create"},
	} {
		t.Run(fmt.Sprintf("%s/%v", tc.state, tc.features), func(t *testing.T) {
			info, recov, del, create := getDeviceInfo, recoverDevice, deleteDevice, createAndServe
			t.Cleanup(func() { getDeviceInfo, recoverDevice, deleteDevice, createAndServe = info, recov, del, create })
			var calls []string
			getDeviceInfo = func(uint32) (ublk.KernelDeviceInfo, error) {
				return ublk.KernelDeviceInfo{State: tc.state, Features: tc.features}, nil
			}
			recoverDevice = func(context.Context, uint32, ublk.DeviceParams, *ublk.Options) (*ublk.Device, error) {
				calls = append(calls, "recover")
				return nil, nil
			}
			deleteDevice = func(uint32) error {
				calls = append(calls, "delete")
				return nil
			}
			createAndServe = func(context.Context, ublk.DeviceParams, *ublk.Options) (*ublk.Device, error) {
				calls = append(calls, "create")
				return nil, nil
			}
			if _, err := recoverOrCreate(context.Background(), 7, ublk.DeviceParams{}, nil); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(calls, " "); got != tc.want {
				t.Errorf("calls = %q, want %q", got, tc.want)
			}
		})
	}
}
