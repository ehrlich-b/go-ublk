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
	createAndServe = func(context.Context, ublk.DeviceParams, *ublk.Options) (memoryDevice, error) {
		return memoryDevice{}, call("create")
	}
	deleteDevice = func(uint32) error { return call("delete") }
	listDevices = func() ([]uint32, error) { return nil, call("list") }
	createProfile = func(path string) (*os.File, error) {
		fmt.Fprintln(os.Stderr, "TEST_FILE_OPEN profile")
		return os.Create(path)
	}
	os.Args = append([]string{"ublk-mem"}, strings.Split(os.Getenv("GO_UBLK_PREFLIGHT_ARGS"), "\x1f")...)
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
		{"invalid-size", []string{"-size", "not-a-size"}, "size", 1},
		{"zero-size", []string{"-size", "0"}, "size", 1},
		{"negative-size", []string{"-size", "-512"}, "size", 1},
		{"tiny-size", []string{"-size", "1"}, "size", 1},
		{"size-overflow", []string{"-size", "8589934592G"}, "size", 1},
		{"int-overflow", []string{"-depth", "999999999999999999999999999"}, "invalid value", 2},
		{"unaligned-size", []string{"-size", "513"}, "size", 1},
		{"rounding-overflow", []string{"-zip", "-size", "9223372036854775296"}, "size", 1},
		{"minimal-invalid-depth", []string{"-minimal", "-depth", "0"}, "QueueDepth is 0", 1},
		{"minimal-invalid-queues", []string{"-minimal", "-queues", "-1"}, "NumQueues is -1", 1},
		{"minimal-conflict", []string{"-minimal", "-queues", "2"}, "-minimal", 1},
		{"delete-create", []string{"-del", "all"}, "-del", 1},
		{"queue-int-overflow", []string{"-queues", "999999999999999999999999999"}, "invalid value", 2},
		{"bad-dispatch", []string{"-dispatch", "fast"}, "-dispatch", 1},
		{"bad-cpus", []string{"-cpus", "-1"}, "CPU", 1},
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
			heap := filepath.Join(dir, "heap.prof")
			if err := os.WriteFile(heap, seed, 0600); err != nil {
				t.Fatal(err)
			}
			before := sha256.Sum256(seed)
			args := []string{"-size", "4096", "-cpuprofile", path, "-memprofile", heap}
			args = append(args, tc.args...)
			out, code := runPreflight(t, args)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			after := sha256.Sum256(data)
			heapData, err := os.ReadFile(heap)
			if err != nil {
				t.Fatal(err)
			}
			heapAfter := sha256.Sum256(heapData)
			calls := strings.Count(out, "TEST_CONTROLLER_CALL")
			opens := strings.Count(out, "TEST_FILE_OPEN")
			usage := strings.Contains(out, "Usage of")
			diagnostic := strings.Contains(out, tc.diagnostic)
			record := map[string]any{
				"name": "mem/" + tc.name, "args": args, "output": out,
				"before_sha256": fmt.Sprintf("%x", before), "after_sha256": fmt.Sprintf("%x", after),
				"heap_before_sha256": fmt.Sprintf("%x", before), "heap_after_sha256": fmt.Sprintf("%x", heapAfter),
				"expected": map[string]any{"exit_code": tc.code, "file_preserved": true, "controller_calls": 0, "file_opens": 0, "usage": true, "diagnostic": tc.diagnostic},
				"actual":   map[string]any{"exit_code": code, "file_preserved": before == after && before == heapAfter, "controller_calls": calls, "file_opens": opens, "usage": usage, "diagnostic_matched": diagnostic},
			}
			encoded, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("PRESERVATION %s", encoded)
			if code != tc.code || before != after || before != heapAfter || calls != 0 || opens != 0 || !usage || !diagnostic {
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
	for _, args := range [][]string{
		{"-size", "4096"},
		{"-size", "4096", "-zip"},
		{"-size", "4096", "-minimal", "-queues", "1", "-depth", "1"},
		{"-size", "4096", "-queues", "4096", "-depth", "4096"},
		{"-del", "7"},
		{"-del", "all"},
	} {
		out, code := runPreflight(t, args)
		if code != 1 || strings.Count(out, "TEST_CONTROLLER_CALL") != 1 || !strings.Contains(out, "fake controller") {
			t.Fatalf("fake boundary not exercised: args=%q exit=%d output=%s", args, code, out)
		}
	}
}

func TestDispatchFlags(t *testing.T) {
	for name, want := range map[string]ublk.DispatchMode{
		"goroutine": ublk.DispatchGoroutine, "pool": ublk.DispatchPool,
		"auto": ublk.DispatchAuto, "adaptive": ublk.DispatchAdaptive,
	} {
		got, err := parseDispatch(name)
		if err != nil || got != want {
			t.Fatalf("-dispatch %s: got %d, %v, want %d", name, got, err, want)
		}
	}
}
