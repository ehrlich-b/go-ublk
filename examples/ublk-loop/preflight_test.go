package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ublk.ehrlich.dev/go-ublk"
)

// Every control-plane entry point is replaced, so even a regression cannot
// inspect, recover, delete or create a real device.
func TestPreflightHelperProcess(t *testing.T) {
	if os.Getenv("GO_UBLK_PREFLIGHT_HELPER") != "1" {
		t.Skip("subprocess only")
	}
	call := func(op string) error {
		fmt.Fprintln(os.Stderr, "TEST_CONTROLLER_CALL", op)
		return errors.New("fake controller: " + op)
	}
	createAndServe = func(context.Context, ublk.DeviceParams, *ublk.Options) (*ublk.Device, error) {
		return nil, call("create")
	}
	deleteDevice = func(uint32) error { return call("delete") }
	listDevices = func() ([]uint32, error) { return nil, call("list") }
	getDeviceInfo = func(id uint32) (ublk.KernelDeviceInfo, error) {
		_ = call("info")
		if id == 8 {
			return ublk.KernelDeviceInfo{Features: ublk.FeatureUserRecovery}, nil
		}
		return ublk.KernelDeviceInfo{}, nil
	}
	recoverDevice = func(context.Context, uint32, ublk.DeviceParams, *ublk.Options) (*ublk.Device, error) {
		return nil, call("recover")
	}
	openBacking = func(path string, size int64, ro, sync bool) (*loopBackend, error) {
		fmt.Fprintln(os.Stderr, "TEST_FILE_OPEN backing")
		return openLoop(path, size, ro, sync)
	}
	os.Args = append([]string{"ublk-loop"}, strings.Split(os.Getenv("GO_UBLK_PREFLIGHT_ARGS"), "\x1f")...)
	main()
}

func runPreflight(t *testing.T, args []string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPreflightHelperProcess$")
	cmd.Env = append(os.Environ(), "GO_UBLK_PREFLIGHT_HELPER=1", "GO_UBLK_PREFLIGHT_ARGS="+strings.Join(args, "\x1f"))
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	exit, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatal(err)
	}
	return string(out), exit.ExitCode()
}

func TestPreflightPreservation(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		diagnostic string
		code       int
	}{
		{"zero-depth", []string{"-depth", "0"}, "QueueDepth is 0", 1},
		{"negative-queues", []string{"-queues", "-1"}, "NumQueues is -1", 1},
		{"negative-depth", []string{"-depth", "-1"}, "QueueDepth is -1", 1},
		{"large-depth", []string{"-depth", "4097"}, "QueueDepth is 4097", 1},
		{"large-queues", []string{"-queues", "4097"}, "NumQueues is 4097", 1},
		{"bad-dispatch", []string{"-dispatch", "fast"}, "-dispatch", 1},
		{"invalid-size", []string{"-size", "not-a-size"}, "size", 1},
		{"zero-size", []string{"-size", "0"}, "size", 1},
		{"negative-size", []string{"-size", "-512"}, "size", 1},
		{"tiny-size", []string{"-size", "1"}, "size", 1},
		{"size-overflow", []string{"-size", "8589934592G"}, "size", 1},
		{"int-overflow", []string{"-depth", "999999999999999999999999999"}, "invalid value", 2},
		{"recovery-ordering", []string{"-recovery", "-id", "7", "-depth", "0"}, "QueueDepth is 0", 1},
		{"recovery-queues", []string{"-recovery", "-id", "7", "-queues", "-1"}, "NumQueues is -1", 1},
		{"recovery-delete", []string{"-recovery", "-del", "7"}, "-del", 1},
		{"delete-create", []string{"-del", "all"}, "-del", 1},
		{"read-only-sync", []string{"-read-only", "-sync"}, "read-only", 1},
		{"read-only-grow", []string{"-read-only"}, "read-only", 1},
		{"id-overflow", []string{"-id", "4294967296"}, "-id", 1},
		{"negative-id", []string{"-id", "-2"}, "-id", 1},
		{"id-int-overflow", []string{"-id", "999999999999999999999999999"}, "invalid value", 2},
	}
	selected := 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			selected++
			dir := t.TempDir()
			path := filepath.Join(dir, "existing.dat")
			seed := []byte(strings.Repeat("preserve-existing-data", 200))
			if err := os.WriteFile(path, seed, 0600); err != nil {
				t.Fatal(err)
			}
			before := sha256.Sum256(seed)
			args := []string{"-file", path, "-size", "8192"}
			args = append(args, tc.args...)
			out, code := runPreflight(t, args)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			after := sha256.Sum256(data)
			calls := strings.Count(out, "TEST_CONTROLLER_CALL")
			opens := strings.Count(out, "TEST_FILE_OPEN")
			usage := strings.Contains(out, "Usage of")
			diagnostic := strings.Contains(out, tc.diagnostic)
			record := map[string]any{
				"name": "loop/" + tc.name, "args": args, "output": out,
				"before_sha256": fmt.Sprintf("%x", before), "after_sha256": fmt.Sprintf("%x", after),
				"expected": map[string]any{"exit_code": tc.code, "file_preserved": true, "controller_calls": 0, "file_opens": 0, "usage": true, "diagnostic": tc.diagnostic},
				"actual":   map[string]any{"exit_code": code, "file_preserved": before == after, "controller_calls": calls, "file_opens": opens, "usage": usage, "diagnostic_matched": diagnostic},
			}
			encoded, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("PRESERVATION %s", encoded)
			if code != tc.code || before != after || calls != 0 || opens != 0 || !usage || !diagnostic {
				t.Fatalf("preflight rejected unsafely: %s\n%s", encoded, out)
			}
		})
	}
	if selected == 0 {
		t.Fatal("no preservation cases selected")
	}
}

// This positive control proves that the subprocess really installed the
// counters and reaches the fake boundary for valid serving options.
func TestPreflightControllerCounter(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
		calls int
		op    string
	}{
		{"create", nil, 1, "create"},
		{"queue-limits", []string{"-depth", "4096", "-queues", "4096"}, 1, "create"},
		{"read-only", []string{"-read-only", "-size", "512"}, 1, "create"},
		{"recovery-delete", []string{"-recovery", "-id", "7"}, 2, "delete"},
		{"recovery-takeover", []string{"-recovery", "-id", "8"}, 2, "recover"},
		{"delete", []string{"-del", "7"}, 1, "delete"},
		{"list", []string{"-del", "all"}, 1, "list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "backing")
			if err := os.WriteFile(path, make([]byte, 4096), 0600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"-file", path, "-size", "4096"}, tc.extra...)
			if tc.name == "delete" || tc.name == "list" {
				args = tc.extra
			}
			out, code := runPreflight(t, args)
			if code != 1 || strings.Count(out, "TEST_CONTROLLER_CALL") != tc.calls || !strings.Contains(out, "fake controller: "+tc.op) {
				t.Fatalf("fake boundary not exercised: exit=%d output=%s", code, out)
			}
		})
	}
}
