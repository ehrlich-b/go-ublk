// Command goublk-ram is go-ublk's RAM server for lib-ublk's device-free
// conformance test. Built with -tags conformance it serves lib-ublk's fake
// driver (see fake.go); built without, it is an ordinary RAM disk.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"ublk.ehrlich.dev/go-ublk"
)

type ram struct {
	mu   sync.RWMutex
	data []byte
}

func (r *ram) ReadAt(p []byte, off int64) (int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return copy(p, r.data[off:]), nil
}

func (r *ram) WriteAt(p []byte, off int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if control == "drop-writes" {
		return len(p), nil
	}
	return copy(r.data[off:], p), nil
}

func (r *ram) Size() int64  { return int64(len(r.data)) }
func (r *ram) Close() error { return nil }
func (r *ram) Flush() error { return nil }

func (r *ram) Discard(off, n int64) error { return r.WriteZeroes(off, n) }

func (r *ram) WriteZeroes(off, n int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.data[off : off+n])
	return nil
}

// control, set at link time, breaks the server on purpose so that run.py can
// show the test fails: "drop-writes", "ready-twice" or "wrong-geometry".
var control string

// defaultDispatch is set at link time too: the runner passes no extra flags.
var defaultDispatch = "auto"

func main() {
	queues := flag.Int("queues", 2, "hardware queues")
	depth := flag.Int("depth", 64, "queue depth")
	mib := flag.Int64("size-mib", 256, "disk size in MiB")
	dispatch := flag.String("dispatch", defaultDispatch, "auto, inline, pool, goroutine or adaptive")
	flag.Parse()
	if err := run(*queues, *depth, *mib<<20, *dispatch); err != nil {
		fmt.Fprintln(os.Stderr, "goublk-ram:", err)
		os.Exit(1)
	}
}

func deviceParams(queues, depth int, size int64, dispatch string) (ublk.DeviceParams, error) {
	if control == "wrong-geometry" {
		queues, size = 1, size/2
	}
	params := ublk.DefaultParams(&ram{data: make([]byte, size)})
	params.NumQueues, params.QueueDepth = queues, depth
	params.MaxIOSize = 128 << 10
	switch dispatch {
	case "auto":
	case "inline":
		params.Inline = true
	case "pool":
		params.Dispatch = ublk.DispatchPool
	case "goroutine":
		params.Dispatch = ublk.DispatchGoroutine
	case "adaptive":
		params.Dispatch = ublk.DispatchAdaptive
	default:
		return params, fmt.Errorf("unknown dispatch %q", dispatch)
	}
	return params, nil
}

func run(queues, depth int, size int64, dispatch string) error {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	params, err := deviceParams(queues, depth, size, dispatch)
	if err != nil {
		return err
	}
	dev, err := ublk.CreateAndServe(context.Background(), params, nil)
	if err != nil {
		return err
	}
	fmt.Println("READY", dev.Path)
	select {
	case <-stop:
	case <-dev.Done():
	}
	if control == "ready-twice" {
		fmt.Println("READY", dev.Path) // after the I/O, so only the count of records can catch it
	}
	serveErr := dev.Err()
	if err := dev.Close(); err != nil {
		return err
	}
	return serveErr
}
