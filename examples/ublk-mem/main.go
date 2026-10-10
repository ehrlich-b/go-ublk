package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ehrlich-b/go-ublk"
)

// memLogger is a minimal structured logger for this example. It also satisfies
// ublk.Logger, so the library's own output lands in the same place and -v turns
// on both at once — no internal packages needed.
type memLogger struct{ verbose bool }

func (l memLogger) Info(msg string, kv ...any)  { l.emit("INFO", msg, kv...) }
func (l memLogger) Error(msg string, kv ...any) { l.emit("ERROR", msg, kv...) }

func (l memLogger) emit(level, msg string, kv ...any) {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s] %s", level, msg)
	for i := 0; i+1 < len(kv); i += 2 {
		fmt.Fprintf(&b, " %v=%v", kv[i], kv[i+1])
	}
	log.Print(b.String())
}

func (l memLogger) Printf(format string, args ...interface{}) { log.Printf(format, args...) }

func (l memLogger) Debugf(format string, args ...interface{}) {
	if l.verbose {
		log.Printf("debug: "+format, args...)
	}
}

func main() {
	var (
		sizeStr     = flag.String("size", "64M", "Size of the memory disk (e.g., 64M, 1G)")
		backendName = flag.String("backend", "ram", "Backend: ram or null (complete without touching data)")
		inline      = flag.Bool("inline", false, "Run handlers on the queue's I/O thread")
		dispatch    = flag.String("dispatch", "goroutine",
			"Handler dispatch: goroutine, pool, auto or adaptive (ignored with -inline)")
		zip          = flag.Bool("zip", false, "Compress the contents in RAM (flate, 64KB chunks)")
		verbose      = flag.Bool("v", false, "Verbose output")
		minimal      = flag.Bool("minimal", false, "Use minimal resource parameters for debugging")
		numQueues    = flag.Int("queues", 0, "Number of I/O queues (0 = auto-detect based on CPU count)")
		queueDepth   = flag.Int("depth", 64, "Queue depth (number of concurrent I/Os per queue)")
		cpuprofile   = flag.String("cpuprofile", "", "Write CPU profile to file")
		memprofile   = flag.String("memprofile", "", "Write memory profile to file")
		measureBatch = flag.Bool("measure-batch", false, "Measurement only: use UBLK_F_BATCH_IO (kernel 7.0+)")
		measureCopy  = flag.String("measure-copy", "default", "Measurement only: default or user copy")
		measureProbe = flag.Bool("measure-probe", false, "Print kernel capabilities and registered device IDs as JSON, then exit")
		measureInfo  = flag.Bool("measure-info", false, "Print negotiated kernel device information as Measurement: JSON")
		delSpec      = flag.String("del", "",
			"Delete stuck device(s) and exit: a device ID (e.g. 3) or 'all' to reap every registered device")
	)
	flag.Parse()

	if *measureProbe {
		support, err := ublk.Probe()
		if err != nil {
			log.Fatal(err)
		}
		ids, err := ublk.ListDevices()
		if err != nil {
			log.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{
			"known": support.Known, "features": uint64(support.Features), "devices": ids,
		}); err != nil {
			log.Fatal(err)
		}
		return
	}
	userCopy, zeroCopyMode, err := measurementCopy(*measureCopy, false)
	if err != nil {
		log.Fatal(err)
	}

	// Cleanup mode: reap devices left registered by an ungracefully-killed
	// daemon (which pin the ublk_drv module), then exit without serving.
	if *delSpec != "" {
		if err := reapDevices(*delSpec); err != nil {
			log.Fatalf("reap failed: %v", err)
		}
		return
	}

	// Start CPU profiling if requested
	if *cpuprofile != "" {
		f, err := os.Create(*cpuprofile)
		if err != nil {
			log.Fatalf("Could not create CPU profile: %v", err)
		}
		defer f.Close()
		if err := pprof.StartCPUProfile(f); err != nil {
			log.Fatalf("Could not start CPU profile: %v", err)
		}
		defer pprof.StopCPUProfile()
		log.Printf("CPU profiling enabled, will write to %s", *cpuprofile)
	}

	// Parse size
	size, err := parseSize(*sizeStr)
	if err != nil {
		log.Fatalf("Invalid size '%s': %v", *sizeStr, err)
	}

	// The null handler measures dispatch without storage or data access.
	params := ublk.DefaultParams(nil)
	var backend ublk.Backend
	zipped := (*zipBackend)(nil)
	switch *backendName {
	case "ram":
		if *zip {
			zipped = newZipBackend(size)
			backend = zipped
		} else {
			backend = newMemoryBackend(size)
		}
		params.Backend = backend
		defer backend.Close()
	case "null":
		if *zip {
			log.Fatal("-zip requires -backend ram")
		}
		params.Size = size
		params.Handler = nullHandler{}
	default:
		log.Fatalf("invalid backend %q: use ram or null", *backendName)
	}

	// Create device parameters
	params.EnableUserCopy = userCopy
	params.EnableZeroCopy = zeroCopyMode
	params.BatchIO = *measureBatch
	params.Inline = *inline
	switch *dispatch {
	case "goroutine":
		params.Dispatch = ublk.DispatchGoroutine
	case "pool":
		params.Dispatch = ublk.DispatchPool
	case "auto":
		params.Dispatch = ublk.DispatchAuto
	case "adaptive":
		params.Dispatch = ublk.DispatchAdaptive
	default:
		log.Fatalf("invalid dispatch %q: use goroutine, pool, auto or adaptive", *dispatch)
	}
	if *minimal {
		// Use minimal parameters for testing
		params.QueueDepth = 1 // Absolute minimum
		params.NumQueues = 1  // Single queue for minimal mode
	} else {
		params.QueueDepth = *queueDepth
		params.NumQueues = *numQueues // 0 = auto-detect based on CPU count
	}
	// Critical for kernel 6.11+: use ioctl-encoded control commands
	// This sets UBLK_F_CMD_IOCTL_ENCODE in the feature flags sent at ADD_DEV.
	params.EnableIoctlEncode = true

	// Override the library's fail-safe default: a completed write to RAM is
	// already as durable as this backend can ever make it, so there is no cache
	// to flush and no reason to make the kernel send flushes.
	params.VolatileCache = false

	// Set up logging. Options.Logger receives the library's internal
	// diagnostics too, and Debug is what -v used to reach into internal/logging
	// to enable.
	logger := memLogger{verbose: *verbose}
	options := &ublk.Options{Logger: logger, Debug: *verbose}

	if *minimal {
		logger.Info("using minimal queue depth for faster initialization", "depth", params.QueueDepth)
	}
	logger.Info("creating memory disk", "size", formatSize(size), "size_bytes", size,
		"backend", *backendName, "compressed", *zip, "inline", *inline, "dispatch", *dispatch)

	// Create and serve the device
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	device, err := ublk.CreateAndServe(ctx, params, options)
	if err != nil {
		logger.Error("failed to create device", "error", err)
		os.Exit(1)
	}
	defer func() {
		logger.Info("stopping device")
		if err := device.Close(); err != nil {
			logger.Error("error stopping device", "error", err)
		} else {
			logger.Info("device stopped successfully")
		}
	}()

	logger.Info("device created successfully",
		"block_device", device.Path,
		"char_device", device.CharPath,
		"size", formatSize(size),
		"size_bytes", size)

	if *measureInfo {
		info, err := device.KernelInfo()
		if err != nil {
			_ = device.Close()
			log.Fatal(err)
		}
		encoded, err := json.Marshal(info)
		if err != nil {
			_ = device.Close()
			log.Fatal(err)
		}
		fmt.Printf("Measurement: %s\n", encoded)
	}

	fmt.Printf("Device created: %s\n", device.Path)
	fmt.Printf("Character device: %s\n", device.CharPath)
	fmt.Printf("Size: %s (%d bytes)\n", formatSize(size), size)
	fmt.Printf("Queues: %d, Depth: %d\n", device.NumQueues(), params.QueueDepth)
	fmt.Printf("\nYou can now use the device:\n")
	fmt.Printf("  sudo mkfs.ext4 %s\n", device.Path)
	fmt.Printf("  sudo mkdir -p /mnt/ublk\n")
	fmt.Printf("  sudo mount %s /mnt/ublk\n", device.Path)
	fmt.Printf("\nPress Ctrl+C to stop...\n")
	fmt.Printf("Send SIGUSR1 (kill -USR1 %d) to dump goroutine stacks\n", os.Getpid())

	// Set up SIGUSR1 handler for stack trace dumps
	stackDumpCh := make(chan os.Signal, 1)
	signal.Notify(stackDumpCh, syscall.SIGUSR1)
	go func() {
		for range stackDumpCh {
			logger.Info("=== GOROUTINE STACK TRACE DUMP ===")
			buf := make([]byte, 1024*1024) // 1MB buffer
			n := runtime.Stack(buf, true)  // true = all goroutines
			fmt.Fprintf(os.Stderr, "\n=== FULL GOROUTINE STACK DUMP ===\n")
			fmt.Fprintf(os.Stderr, "%s\n", buf[:n])
			fmt.Fprintf(os.Stderr, "=== END STACK DUMP ===\n\n")

			// Also dump to a file
			filename := fmt.Sprintf("ublk-stacks-%d.txt", time.Now().Unix())
			if f, err := os.Create(filename); err == nil {
				fmt.Fprintf(f, "Goroutine stack dump at %s\n", time.Now().Format(time.RFC3339))
				fmt.Fprintf(f, "Process ID: %d\n\n", os.Getpid())
				_, _ = f.Write(buf[:n]) // Best effort write

				// Also dump goroutine profile
				fmt.Fprintf(f, "\n\n=== GOROUTINE PROFILE ===\n")
				_ = pprof.Lookup("goroutine").WriteTo(f, 2) // Best effort write

				f.Close()
				logger.Info("stack trace written to file", "file", filename)
			}
		}
	}()

	// Wait for signal
	// Handle every signal that can arrive during a shutdown, not just the first
	// one. logind sends SIGTERM and then SIGHUP to a session's processes, and an
	// unhandled SIGHUP kills the daemon while Close is still running STOP_DEV,
	// stranding the I/O only this process can complete (TODO Critical Bug #15).
	// A write to a vanished terminal or log pipe must not kill it either.
	signal.Ignore(syscall.SIGPIPE)
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	<-sigCh

	logger.Info("received shutdown signal")

	// Do NOT cancel the context before Close(): device.Close() must run STOP_DEV
	// while the ioLoop goroutines are still processing, so the kernel can drain
	// in-flight I/O before the device stops. Close() then stops the ioLoops itself,
	// in order (STOP_DEV, cancel, DEL_DEV). Cancelling here first strands in-flight
	// requests and hangs STOP_DEV on a busy device (Critical Bug #8).

	// Try cleanup with a generous backstop timeout. device.Close() is now
	// reliable and bounded (STOP_DEV then join then DEL_DEV), but aborting many
	// in-flight requests under heavy load legitimately takes a second or two, so
	// this must be well above that — the old 1s value fired mid-Close under load
	// and force-exited, LEAKING a registered device. The backstop only guards
	// against a genuine wedge; if it ever fires, reap the leak with
	// `ublk-mem --del=all`.
	cleanupDone := make(chan bool)
	go func() {
		if err := device.Close(); err != nil {
			logger.Error("error stopping device", "error", err)
		} else {
			logger.Info("device stopped successfully")
		}
		cleanupDone <- true
	}()

	select {
	case <-cleanupDone:
		// Cleanup completed
	case <-time.After(15 * time.Second):
		// Cleanup wedged well past the expected bound — exit anyway.
		logger.Info("cleanup timeout, forcing exit (device may be left registered; reap with --del=all)")
	}

	// Report what the compressed device actually cost in RAM. Holes (all-zero
	// chunks) are not stored, so an untouched device reports ~0.
	if zipped != nil {
		stored := zipped.compressedBytes()
		ratio := "n/a (nothing stored)"
		if stored > 0 {
			ratio = fmt.Sprintf("%.1fx", float64(size)/float64(stored))
		}
		logger.Info("compressed backend usage",
			"stored", formatSize(stored),
			"addressable", formatSize(size),
			"ratio", ratio)
	}

	// Write memory profile if requested
	if *memprofile != "" {
		f, err := os.Create(*memprofile)
		if err != nil {
			logger.Error("could not create memory profile", "error", err)
		} else {
			runtime.GC() // Get up-to-date statistics
			if err := pprof.WriteHeapProfile(f); err != nil {
				logger.Error("could not write memory profile", "error", err)
			}
			f.Close()
			logger.Info("memory profile written", "file", *memprofile)
		}
	}

	// Stop CPU profiling explicitly (defer won't run with os.Exit)
	if *cpuprofile != "" {
		pprof.StopCPUProfile()
		logger.Info("CPU profile written", "file", *cpuprofile)
	}

	os.Exit(0)
}

// reapDevices deletes stuck ublk devices left registered in the kernel by a
// daemon that was killed ungracefully (e.g. SIGKILL). Such devices have no
// server, cannot service I/O, and pin the ublk_drv module so it can't be
// unloaded. spec is a single device ID or "all" to reap every registered device.
func reapDevices(spec string) error {
	if spec == "all" {
		ids, err := ublk.ListDevices()
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := ublk.DeleteDevice(id); err != nil {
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
	if err := ublk.DeleteDevice(uint32(id)); err != nil {
		return err
	}
	fmt.Printf("device %d: deleted\n", id)
	return nil
}

// parseSize parses a size string like "64M", "1G", "512K"
func parseSize(s string) (int64, error) {
	s = strings.ToUpper(s)

	var multiplier int64 = 1
	var numStr string

	if strings.HasSuffix(s, "K") {
		multiplier = 1024
		numStr = strings.TrimSuffix(s, "K")
	} else if strings.HasSuffix(s, "M") {
		multiplier = 1024 * 1024
		numStr = strings.TrimSuffix(s, "M")
	} else if strings.HasSuffix(s, "G") {
		multiplier = 1024 * 1024 * 1024
		numStr = strings.TrimSuffix(s, "G")
	} else {
		numStr = s
	}

	num, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil {
		return 0, err
	}

	return num * multiplier, nil
}

// formatSize formats a byte count as a human-readable string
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

	units := []string{"K", "M", "G", "T"}
	return fmt.Sprintf("%.1f %sB", float64(bytes)/float64(div), units[exp])
}
