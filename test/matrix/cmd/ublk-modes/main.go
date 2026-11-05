//go:build linux

// ublk-modes runs only in the disposable matrix guest. JSON lines on stdout
// contain the commands, unmodified fio results, feature readback and counters.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	ublk "ublk.ehrlich.dev/go-ublk"
)

const size = 256 << 20
const traceDir = "/sys/kernel/tracing"

func emit(kind string, v any) {
	if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"kind": kind, "data": v}); err != nil {
		panic(err)
	}
}

type fileBackend struct {
	f                               *os.File
	reads, writes, shared, fallback atomic.Int64
	region                          []byte
}

func (b *fileBackend) ReadAt(p []byte, off int64) (int, error) {
	b.reads.Add(1)
	return b.f.ReadAt(p, off)
}
func (b *fileBackend) WriteAt(p []byte, off int64) (int, error) {
	b.writes.Add(1)
	return b.f.WriteAt(p, off)
}
func (b *fileBackend) Size() int64                { return size }
func (b *fileBackend) Close() error               { return nil } // the runner owns the backing file
func (b *fileBackend) Flush() error               { return b.f.Sync() }
func (b *fileBackend) ZeroCopyFile() (int, int64) { return int(b.f.Fd()), 0 }
func (b *fileBackend) HandleRequest(r *ublk.Request) {
	if r.Op == ublk.OpRead || r.Op == ublk.OpWrite {
		alias := false
		if len(r.Data) > 0 && len(b.region) > 0 {
			lo := uintptr(unsafe.Pointer(&b.region[0]))
			p := uintptr(unsafe.Pointer(&r.Data[0]))
			alias = p >= lo && p+uintptr(len(r.Data)) <= lo+uintptr(len(b.region))
		}
		if r.Flags&ublk.FlagSharedMemory != 0 && alias {
			b.shared.Add(1)
		} else {
			b.fallback.Add(1)
		}
	}
	var err error
	switch r.Op {
	case ublk.OpRead:
		_, err = b.ReadAt(r.Data, r.Offset)
	case ublk.OpWrite:
		_, err = b.WriteAt(r.Data, r.Offset)
	case ublk.OpFlush:
		err = b.Flush()
	default:
		err = unix.EOPNOTSUPP
	}
	r.Complete(err)
}
func (b *fileBackend) counters() map[string]int64 {
	return map[string]int64{"backend_reads": b.reads.Load(), "backend_writes": b.writes.Load(), "shared_alias": b.shared.Load(), "shared_fallback": b.fallback.Load()}
}

type server struct {
	dev        *ublk.Device
	b          *fileBackend
	regionFile *os.File
	memPath    string
	index      uint16
}

func newServer(mode, label string, backing *os.File, modern bool) (*server, error) {
	b := &fileBackend{f: backing}
	s := &server{b: b}
	p := ublk.DefaultParams(b)
	p.NumQueues = 1
	p.QueueDepth = 64
	p.MaxIOSize = 1 << 20
	p.NoPartitionScan = modern
	switch mode {
	case "copy":
	case "user-copy":
		p.EnableUserCopy = true
	case "batch":
		p.BatchIO = true
	case "zero-copy-auto":
		p.EnableZeroCopy = true
	case "batch-zero-copy-auto":
		p.EnableZeroCopy = true
		p.BatchIO = true
	case "shared-memory":
		p.Backend = nil
		p.Handler = b
		p.Size = size
		p.SharedMemoryZeroCopy = true
		s.memPath = "/run/" + label + ".iomem"
		f, err := os.OpenFile(s.memPath, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		s.regionFile = f
		if err = f.Truncate(40 << 20); err != nil {
			return nil, err
		}
		b.region, err = unix.Mmap(int(f.Fd()), 0, 40<<20, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown mode %q", mode)
	}
	dev, err := ublk.Create(p, nil)
	if err != nil {
		return nil, err
	}
	s.dev = dev
	fail := func(err error) (*server, error) { _ = s.close(); return nil, err }
	if mode == "shared-memory" {
		s.index, err = dev.RegisterSharedMemory(b.region, false)
		if err != nil {
			return fail(err)
		}
	}
	if err = dev.Start(context.Background()); err != nil {
		return fail(err)
	}
	// Merged adjacent disk requests can refer to nonadjacent fio buffer slots.
	// SHMEM_ZC requires one contiguous registered interval for the whole request.
	// Apply the same no-merge setting to both arms of every comparison.
	tuning := "/sys/block/" + filepath.Base(dev.Path) + "/queue/nomerges"
	if err = os.WriteFile(tuning, []byte("2"), 0600); err != nil {
		return fail(err)
	}
	nomerges, err := os.ReadFile(tuning)
	if err != nil {
		return fail(err)
	}
	info, err := dev.KernelInfo()
	if err != nil {
		return fail(err)
	}
	expected := ublk.Features(0)
	switch mode {
	case "user-copy":
		expected = ublk.FeatureUserCopy
	case "batch":
		expected = ublk.FeatureBatchIO
	case "zero-copy-auto":
		expected = ublk.FeatureZeroCopy | ublk.FeatureAutoBufReg
	case "batch-zero-copy-auto":
		expected = ublk.FeatureBatchIO | ublk.FeatureZeroCopy | ublk.FeatureAutoBufReg
	case "shared-memory":
		expected = ublk.FeatureSharedMemoryZC
	}
	emit("device", map[string]any{"label": label, "mode": mode, "kernel_info": info, "features": info.Features.String(), "required": expected.String(), "iomem": s.memPath, "nomerges": strings.TrimSpace(string(nomerges))})
	if !info.Features.Has(expected) {
		return fail(fmt.Errorf("%s: kernel cleared %s", mode, expected))
	}
	return s, nil
}
func (s *server) close() error {
	if s.dev == nil {
		return nil
	}
	if s.regionFile != nil {
		if err := s.dev.UnregisterSharedMemory(s.index); err != nil {
			return err
		}
	}
	err := s.dev.Close()
	if s.regionFile != nil {
		err = errors.Join(err, unix.Munmap(s.b.region), s.regionFile.Close())
	}
	return err
}

func traceWrite(name, value string) error {
	return os.WriteFile(filepath.Join(traceDir, name), []byte(value), 0600)
}
func traceCounts() (map[string]int64, string, error) {
	paths, err := filepath.Glob(traceDir + "/trace_stat/function*")
	if err != nil {
		return nil, "", err
	}
	if len(paths) == 0 {
		return nil, "", fmt.Errorf("no function profiler stats")
	}
	counts := map[string]int64{}
	var raw strings.Builder
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, "", err
		}
		raw.WriteString(p + "\n" + string(b))
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) > 1 {
				if n, e := strconv.ParseInt(f[1], 10, 64); e == nil {
					counts[f[0]] += n
				}
			}
		}
	}
	return counts, raw.String(), nil
}
func sumPrefix(c map[string]int64, prefix string) int64 {
	var n int64
	for k, v := range c {
		if strings.HasPrefix(k, prefix) {
			n += v
		}
	}
	return n
}
func fio(s *server, label string, args ...string) (map[string]any, error) {
	cmdArgs := []string{"--name=" + label, "--filename=" + s.dev.Path, "--ioengine=io_uring", "--direct=1", "--numjobs=1", "--size=256m", "--iodepth=32", "--group_reporting=1", "--output-format=json", "--eta=never"}
	if s.memPath != "" {
		cmdArgs = append(cmdArgs, "--mem=mmapshared:"+s.memPath)
	}
	cmdArgs = append(cmdArgs, args...)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "fio", cmdArgs...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	started := time.Now()
	before := s.b.counters()
	out, err := cmd.Output()
	var result map[string]any
	parseErr := json.Unmarshal(out, &result)
	counters := s.b.counters()
	for k, v := range before {
		counters[k] -= v
	}
	var output any = result
	if parseErr != nil {
		output = string(out)
	}
	emit("fio", map[string]any{"label": label, "command": append([]string{"fio"}, cmdArgs...), "wall_s": time.Since(started).Seconds(), "result": output, "backend": counters, "stderr": stderr.String(), "ok": err == nil && parseErr == nil})
	if err != nil {
		return nil, fmt.Errorf("%s: fio: %w: %s", label, err, stderr.String())
	}
	if parseErr != nil {
		return nil, parseErr
	}
	jobs, ok := result["jobs"].([]any)
	if !ok || len(jobs) != 1 {
		return nil, fmt.Errorf("%s: missing fio job", label)
	}
	job := jobs[0].(map[string]any)
	if job["error"] != float64(0) {
		return nil, fmt.Errorf("%s: fio error %v", label, job["error"])
	}
	return result, nil
}
func verify(s *server, mode string) error {
	if err := traceWrite("function_profile_enabled", "1"); err != nil {
		return err
	}
	before, _, err := traceCounts()
	if err != nil {
		return err
	}
	bc := s.b.counters()
	_, fioErr := fio(s, "verify-"+mode, "--rw=write", "--bs=128k", "--verify=crc32c", "--do_verify=1", "--verify_fatal=1", "--verify_async=0")
	stopErr := traceWrite("function_profile_enabled", "0")
	after, raw, traceErr := traceCounts()
	for k, v := range before {
		after[k] -= v
	}
	counters := s.b.counters()
	for k, v := range bc {
		counters[k] -= v
	}
	emit("proof", map[string]any{"mode": mode, "kernel_functions": after, "raw_profile": raw, "backend": counters, "verify_bytes": size, "verify_ok": fioErr == nil})
	if err := errors.Join(fioErr, stopErr, traceErr); err != nil {
		return err
	}
	copied := sumPrefix(after, "ublk_copy_user_pages")
	if strings.Contains(mode, "zero-copy") {
		if copied != 0 || counters["backend_reads"] != 0 || counters["backend_writes"] != 0 || after["io_read_fixed"] == 0 || after["io_write_fixed"] == 0 || sumPrefix(after, "ublk_register_io_buf") != 0 {
			return fmt.Errorf("%s: zero-copy/automatic-registration proof failed", mode)
		}
	} else if mode == "shared-memory" {
		if copied != 0 || counters["shared_alias"] == 0 || counters["shared_fallback"] != 0 {
			return fmt.Errorf("shared-memory proof failed")
		}
	} else if copied == 0 {
		return fmt.Errorf("%s: copy control did not reach instrumented copy function", mode)
	}
	return nil
}
func run() error {
	seconds := flag.Int("seconds", 3, "measurement seconds per sample (plus one second ramp)")
	blocks := flag.Int("blocks", 2, "ABBA blocks per workload")
	modeFlag := flag.String("modes", "", "comma-separated modes; empty selects by kernel")
	proofOnly := flag.Bool("proof-only", false, "verify paths without timing")
	flag.Parse()
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	if os.Geteuid() != 0 || host != "matrix" || !strings.Contains(string(cmdline), "goublk.modes=1") {
		return fmt.Errorf("requires disposable matrix guest with goublk.modes=1")
	}
	uname, err := exec.Command("uname", "-r").Output()
	if err != nil {
		return err
	}
	kernel := strings.TrimSpace(string(uname))
	modern := strings.HasPrefix(kernel, "7.")
	if *seconds < 1 || *blocks < 1 {
		return fmt.Errorf("positive seconds and blocks required")
	}
	probe, err := exec.Command("/payload/bin/ublk-probe").Output()
	if err != nil {
		return err
	}
	version, err := exec.Command("fio", "--version").Output()
	if err != nil {
		return err
	}
	emit("meta", map[string]any{"kernel": kernel, "cmdline": string(cmdline), "probe": json.RawMessage(probe), "fio": strings.TrimSpace(string(version)), "seconds": *seconds, "blocks": *blocks, "size": size, "queues": 1, "depth": 64, "smp": 2, "proof_only": *proofOnly})
	if err = unix.Mount("tracefs", traceDir, "tracefs", 0, ""); err != nil && !errors.Is(err, unix.EBUSY) {
		return err
	}
	functions, err := os.ReadFile(traceDir + "/available_filter_functions")
	if err != nil {
		return err
	}
	var selected []string
	for _, l := range strings.Split(string(functions), "\n") {
		f := strings.Fields(l)
		if len(f) > 0 && (strings.HasPrefix(f[0], "ublk_") || strings.HasPrefix(f[0], "__ublk_") || f[0] == "io_read_fixed" || f[0] == "io_write_fixed") {
			selected = append(selected, f[0])
		}
	}
	if err = traceWrite("set_ftrace_filter", strings.Join(selected, "\n")); err != nil {
		return err
	}
	emit("trace-filter", selected)
	backing, err := os.OpenFile("/run/backing", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer backing.Close()
	if err = backing.Truncate(size); err != nil {
		return err
	}
	modes := []string{"copy", "zero-copy-auto"}
	if modern {
		modes = []string{"copy", "user-copy", "batch", "zero-copy-auto", "batch-zero-copy-auto", "shared-memory"}
	}
	if *modeFlag != "" {
		modes = strings.Split(*modeFlag, ",")
	}
	for _, mode := range modes {
		fmt.Fprintln(os.Stderr, "=== mode", mode)
		if err = pair(mode, backing, modern, *seconds, *blocks, *proofOnly); err != nil {
			return err
		}
	}
	log, err := exec.Command("dmesg").Output()
	if err != nil {
		return err
	}
	warnings := regexp.MustCompile(`(?m)^.*(?:WARNING:|BUG:|Oops:|Kernel panic|UBSAN:|KASAN:|general protection fault|INFO: task .*blocked for more than).*$`).FindAllString(string(log), -1)
	emit("kernel-log", map[string]any{"warnings": warnings, "dmesg": string(log)})
	if len(warnings) > 0 {
		return fmt.Errorf("kernel warnings: %v", warnings)
	}
	return nil
}
func pair(mode string, backing *os.File, modern bool, seconds, blocks int, proofOnly bool) (err error) {
	b, err := newServer(mode, mode, backing, modern)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, b.close()) }()
	if err = verify(b, mode); err != nil {
		return err
	}
	if proofOnly {
		return nil
	}
	a, err := newServer("copy", mode+"-control", backing, modern)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, a.close()) }()
	for _, work := range []string{"randread", "read"} {
		bs := "4k"
		if work == "read" {
			bs = "1m"
		}
		for block := 0; block < blocks; block++ {
			for pos, arm := range []string{"A", "B", "B", "A"} {
				s := a
				if arm == "B" {
					s = b
				}
				label := fmt.Sprintf("%s-%s-%d-%d-%s", mode, work, block, pos, arm)
				if _, err = fio(s, label, "--rw="+work, "--bs="+bs, "--time_based=1", "--runtime="+strconv.Itoa(seconds), "--ramp_time=1", "--randrepeat=1", "--randseed=1907"); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func main() {
	err := run()
	if err != nil {
		emit("finished", map[string]any{"ok": false, "error": err.Error()})
		os.Exit(1)
	}
	emit("finished", map[string]any{"ok": true})
}
