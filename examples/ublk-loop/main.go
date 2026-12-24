// Command ublk-loop exports a regular file as a block device, the way losetup
// does, using only go-ublk's public API.
//
// It is the counterpart to ublk-mem: where that example shows the smallest
// possible backend, this one shows the parts a real backend has to get right —
// concurrent positional I/O, sparse allocation, discard that actually returns
// space, and an honest answer to "is a completed write durable yet?"
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ublk.ehrlich.dev/go-ublk"
)

// Controller entry points are replaceable by device-free CLI tests.
var (
	createAndServe = ublk.CreateAndServe
	deleteDevice   = ublk.DeleteDevice
	listDevices    = ublk.ListDevices
	getDeviceInfo  = ublk.GetDeviceInfo
	recoverDevice  = ublk.Recover
	openBacking    = openLoop
	shutdownAfter  = time.After
)

type deviceLifecycle interface {
	Done() <-chan struct{}
	Err() error
	Close() error
	Detach() error
}

var lifecycleFor = func(device *ublk.Device) deviceLifecycle { return device }

// Reject CLI mistakes before opening files or entering the control plane.
func usageError(format string, args ...any) {
	log.Printf(format, args...)
	flag.Usage()
	os.Exit(1)
}

// These are the ublk ABI limits, matching the library's parameter validation.
func validateQueues(depth, queues int) error {
	if depth < 1 || depth > 4096 {
		return fmt.Errorf("-depth: QueueDepth is %d; must be from 1 to 4096", depth)
	}
	if queues < 0 || queues > 4096 {
		return fmt.Errorf("-queues: NumQueues is %d; must be from 0 to 4096", queues)
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	var (
		path       = flag.String("file", "", "Backing file to export (required; created if missing)")
		sizeStr    = flag.String("size", "", "Device size (e.g. 1G); default is the file's current size")
		numQueues  = flag.Int("queues", 0, "Number of I/O queues (0 = auto-detect based on CPU count)")
		queueDepth = flag.Int("depth", 64, "Queue depth (number of concurrent I/Os per queue)")
		inline     = flag.Bool("inline", false, "Run handlers on the queue's I/O thread (file I/O can stall the queue)")
		dispatch   = flag.String("dispatch", "goroutine",
			"Handler dispatch: goroutine, pool, auto or adaptive (ignored with -inline or -zero-copy)")
		syncWrites = flag.Bool("sync", false, "Open the file O_DSYNC and advertise a write-through device")
		readOnly   = flag.Bool("read-only", false, "Export the file read-only")
		verbose    = flag.Bool("v", false, "Verbose output")
		delSpec    = flag.String("del", "", "Delete stuck device(s) and exit: a device ID (e.g. 3) or 'all'")
		devID      = flag.Int("id", -1, "Device ID to request, giving a stable /dev/ublkbN (-1 = first free)")
		zeroCopy   = flag.Bool("zero-copy", false, "Serve requests zero-copy: the kernel moves data between requests and the file with io_uring (kernel 6.15+)")
		recovery   = flag.Bool("recovery", false, "Keep the block device across server restarts: requeue in-flight I/O if the server dies, take an existing device -id over on start, and Detach on SIGUSR2 for upgrades")
	)
	flag.Parse()

	if err := validateQueues(*queueDepth, *numQueues); err != nil {
		usageError("%v", err)
	}
	// Validate before opening or resizing the backing file. The file backend
	// can block, so auto and adaptive keep it on goroutines.
	modes := map[string]ublk.DispatchMode{
		"goroutine": ublk.DispatchGoroutine, "pool": ublk.DispatchPool,
		"auto": ublk.DispatchAuto, "adaptive": ublk.DispatchAdaptive,
	}
	mode, ok := modes[*dispatch]
	if !ok {
		usageError("invalid -dispatch %q, use goroutine, pool, auto or adaptive", *dispatch)
	}
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	if *delSpec != "" {
		for _, name := range []string{"file", "size", "queues", "depth", "inline", "dispatch", "sync", "read-only", "id", "zero-copy", "recovery"} {
			if explicit[name] {
				usageError("-del cannot be combined with -%s", name)
			}
		}
		if *delSpec != "all" {
			if _, err := strconv.ParseUint(*delSpec, 10, 32); err != nil {
				usageError("invalid -del value %q (want a device ID or 'all')", *delSpec)
			}
		}
	}

	// Cleanup mode: reap devices left registered by an ungracefully-killed
	// server, which stay in the kernel and pin the ublk_drv module.
	if *delSpec != "" {
		if err := reapDevices(*delSpec); err != nil {
			log.Fatalf("reap failed: %v", err)
		}
		return nil
	}

	if *path == "" {
		fmt.Fprintln(os.Stderr, "-file is required")
		flag.Usage()
		os.Exit(2)
	}

	var size int64
	if *sizeStr != "" || explicit["size"] {
		var err error
		if size, err = parseSize(*sizeStr); err != nil {
			usageError("invalid size %q: %v", *sizeStr, err)
		}
	}

	if *devID < -1 || int64(*devID) > math.MaxInt32 {
		usageError("-id must be -1 or from 0 to %d", math.MaxInt32)
	}
	if size != 0 && size < loopBlockSize {
		usageError("-size must be at least %d bytes", loopBlockSize)
	}
	if *readOnly && *syncWrites {
		usageError("-read-only cannot be combined with -sync")
	}
	// Stat is read-only: reject missing capacity and read-only growth without
	// opening (and potentially creating) the backing file.
	if size == 0 || *readOnly {
		info, err := os.Stat(*path)
		if err != nil {
			usageError("backing file: %v", err)
		}
		if size == 0 && info.Size() < loopBlockSize {
			usageError("backing file is smaller than one %d-byte block (pass -size)", loopBlockSize)
		}
		if *readOnly && size > info.Size() {
			usageError("-read-only file is %d bytes; cannot grow it to -size %d", info.Size(), size)
		}
	}

	backend, err := openBacking(*path, size, *readOnly, *syncWrites)
	if err != nil {
		log.Fatalf("open %s: %v", *path, err)
	}
	// The device does not own the backend: Device.Close() tears down the kernel
	// device and leaves the backend alone, so closing it is the caller's job.
	defer func() { _ = backend.Close() }()

	params := ublk.DefaultParams(backend)
	params.QueueDepth = *queueDepth
	params.NumQueues = *numQueues // 0 = auto-detect based on CPU count
	params.LogicalBlockSize = loopBlockSize
	params.ReadOnly = *readOnly
	params.DeviceID = int32(*devID)
	params.EnableZeroCopy = *zeroCopy
	params.Inline = *inline
	params.Dispatch = mode

	// The durability contract, stated once, in the one place that knows the
	// answer. Buffered writes to a file are in the page cache when WriteAt
	// returns — NOT on the disk — so the device must advertise a volatile write
	// cache; that is what makes the kernel send us the FLUSH we turn into
	// fsync. Under -sync the file is O_DSYNC, every write is already durable
	// when it completes, and advertising no cache is then the truthful answer
	// (and saves the flush round-trips).
	params.VolatileCache = !*syncWrites

	options := &ublk.Options{Logger: stderrLogger{verbose: *verbose}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var device *ublk.Device
	if *recovery {
		params.Recovery = ublk.RecoveryReissue
		device, err = recoverOrCreate(ctx, *devID, params, options)
	} else {
		device, err = createAndServe(ctx, params, options)
	}
	if err != nil {
		log.Fatalf("create device: %v", err)
	}

	cache := "volatile (writes need a flush to be durable; the kernel will send them)"
	if *syncWrites {
		cache = "write-through (O_DSYNC: every write is durable before it completes)"
	}
	fmt.Printf("Device created: %s\n", device.Path)
	fmt.Printf("Backing file:   %s\n", *path)
	fmt.Printf("Size:           %s (%d bytes)\n", formatSize(device.Size()), device.Size())
	fmt.Printf("Queues:         %d, Depth: %d\n", device.NumQueues(), params.QueueDepth)
	fmt.Printf("Write cache:    %s\n", cache)
	if *readOnly {
		fmt.Printf("Mode:           read-only (writes fail with EPERM at the block layer)\n")
	}
	fmt.Printf("\n  sudo mkfs.ext4 %s && sudo mount %s /mnt\n", device.Path, device.Path)
	fmt.Printf("\nPress Ctrl+C to stop...\n")
	sdNotify("READY=1")

	// Handle every signal that can arrive during a shutdown, not just the first
	// one. logind sends SIGTERM and then SIGHUP to a session's processes, and an
	// unhandled SIGHUP kills the daemon while Close is still running STOP_DEV,
	// stranding the I/O only this process can complete (TODO Critical Bug #15).
	// A write to a vanished terminal or log pipe must not kill it either.
	signal.Ignore(syscall.SIGPIPE)
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGUSR2)
	lifecycle := lifecycleFor(device)
	var sig os.Signal
	select {
	case sig = <-sigCh:
	case <-lifecycle.Done():
		log.Printf("device stopped serving: %v", lifecycle.Err())
		if err := lifecycle.Err(); err != nil && *recovery {
			sdNotify("STOPPING=1")
			return leaveForRecovery(device.ID, lifecycle, err)
		}
	}
	sdNotify("STOPPING=1")

	// SIGUSR2 with -recovery hands the device to the next server instead of
	// deleting it: the block device, and anything mounted on it, stays.
	if sig == syscall.SIGUSR2 && *recovery {
		if err := lifecycle.Detach(); err != nil {
			log.Fatalf("detach: %v", err)
		}
		fmt.Printf("detached %s; start the new server to take it over\n", device.Path)
		return nil
	}
	fmt.Println("\nreceived shutdown signal")

	// Close runs STOP_DEV while the queues are still serving, so the kernel
	// can drain in-flight I/O through them, then deletes the device.
	closeResult := make(chan error, 1)
	go func() {
		closeResult <- lifecycle.Close()
	}()

	// Close() is bounded, but aborting a lot of in-flight I/O legitimately
	// takes a moment. This backstop only guards against a genuine wedge; if it
	// fires, the device may still be registered — reap it with -del=all.
	select {
	case err := <-closeResult:
		if err != nil {
			return fmt.Errorf("error stopping device: %w", err)
		}
		fmt.Println("device stopped")
		return nil
	case <-shutdownAfter(15 * time.Second):
		return errors.New("cleanup timeout, forcing exit (device may be left registered; reap with -del=all)")
	}
}

// leaveForRecovery ends a server whose device failed under it. The kernel still
// has the block device and holds its I/O, so it is let go of, not deleted, and
// the next start takes it over (systemd restarts the service). Only a device
// that somebody stopped is dead for good and is deleted.
func leaveForRecovery(id uint32, lifecycle deviceLifecycle, cause error) error {
	if err := lifecycle.Detach(); err != nil {
		log.Printf("detach: %v", err)
	}
	info, err := getDeviceInfo(id)
	if err != nil {
		return fmt.Errorf("%w; the device was not found afterwards: %w", cause, err)
	}
	if info.State == ublk.KernelStateDead {
		if err := deleteDevice(id); err != nil {
			return fmt.Errorf("%w; the device was stopped, and deleting it failed: %w", cause, err)
		}
		return fmt.Errorf("%w; the device had been stopped and is deleted", cause)
	}
	return fmt.Errorf("%w; the device is kept (kernel state %s), start the server again with -id=%d to recover it", cause, info.State, id)
}

// stderrLogger implements ublk.Logger, the public logging hook: two methods over
// whatever logger the caller already has.
type stderrLogger struct{ verbose bool }

func (l stderrLogger) Printf(format string, args ...interface{}) {
	log.Printf(format, args...)
}

func (l stderrLogger) Debugf(format string, args ...interface{}) {
	if l.verbose {
		log.Printf("debug: "+format, args...)
	}
}

// reapDevices deletes ublk devices left registered in the kernel by a server
// that was killed ungracefully. spec is a device ID or "all".
func reapDevices(spec string) error {
	if spec == "all" {
		ids, err := listDevices()
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := deleteDevice(id); err != nil {
				fmt.Printf("device %d: %v\n", id, err)
			} else {
				fmt.Printf("device %d: deleted\n", id)
			}
		}
		return nil
	}

	id, err := strconv.Atoi(spec)
	if err != nil || id < 0 {
		return fmt.Errorf("invalid -del value %q (want a device ID or 'all')", spec)
	}
	if err := deleteDevice(uint32(id)); err != nil {
		return err
	}
	fmt.Printf("device %d: deleted\n", id)
	return nil
}

// parseSize parses a size string like "64M", "1G", "512K".
func parseSize(s string) (int64, error) {
	s = strings.ToUpper(s)

	var multiplier int64 = 1
	var numStr string

	switch {
	case strings.HasSuffix(s, "K"):
		multiplier = 1024
		numStr = strings.TrimSuffix(s, "K")
	case strings.HasSuffix(s, "M"):
		multiplier = 1024 * 1024
		numStr = strings.TrimSuffix(s, "M")
	case strings.HasSuffix(s, "G"):
		multiplier = 1024 * 1024 * 1024
		numStr = strings.TrimSuffix(s, "G")
	default:
		numStr = s
	}

	num, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil {
		return 0, err
	}
	if num <= 0 || num > math.MaxInt64/multiplier {
		return 0, fmt.Errorf("size must be positive and fit in int64 bytes")
	}
	return num * multiplier, nil
}

// formatSize formats a byte count as a human-readable string.
func formatSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}

	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}

	units := []string{"K", "M", "G", "T", "P", "E"}
	return fmt.Sprintf("%.1f %sB", float64(bytes)/float64(div), units[exp])
}

// sdNotify sends a state change to systemd when running as a Type=notify
// service, so a mount ordered After= this unit waits until /dev/ublkbN is live.
// It does nothing outside systemd.
func sdNotify(state string) {
	name := os.Getenv("NOTIFY_SOCKET")
	if name == "" {
		return
	}
	if name[0] == '@' {
		name = "\x00" + name[1:] // abstract socket
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: name, Net: "unixgram"})
	if err != nil {
		log.Printf("sd_notify %s: %v", state, err)
		return
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte(state)); err != nil {
		log.Printf("sd_notify %s: %v", state, err)
	}
}

// recoverOrCreate takes over device id if a previous server left it behind
// with recovery enabled (crashed, or detached for an upgrade), and otherwise
// creates it. A leftover device without recovery cannot be taken over, nor can
// a dead one, whose server went away before starting it or after stopping it:
// those are deleted first.
func recoverOrCreate(ctx context.Context, id int, params ublk.DeviceParams, options *ublk.Options) (*ublk.Device, error) {
	if id < 0 {
		return createAndServe(ctx, params, options)
	}
	info, err := getDeviceInfo(uint32(id))
	if err != nil {
		return createAndServe(ctx, params, options) // no such device
	}
	if info.Features.Has(ublk.FeatureUserRecovery) && info.State != ublk.KernelStateDead {
		log.Printf("taking over device %d (kernel state %s)", id, info.State)
		return recoverDevice(ctx, uint32(id), params, options)
	}
	log.Printf("deleting leftover device %d, which cannot be recovered (kernel state %s, features %v)", id, info.State, info.Features)
	if err := deleteDevice(uint32(id)); err != nil {
		return nil, err
	}
	return createAndServe(ctx, params, options)
}
