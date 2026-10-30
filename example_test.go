package ublk_test

import (
	"context"
	"fmt"
	"log"
	"os/signal"
	"sync"
	"syscall"

	"github.com/ehrlich-b/go-ublk"
)

type ramDisk struct {
	mu   sync.RWMutex
	data []byte
}

func (r *ramDisk) ReadAt(p []byte, off int64) (int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return copy(p, r.data[off:]), nil
}

func (r *ramDisk) WriteAt(p []byte, off int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return copy(r.data[off:], p), nil
}

func (r *ramDisk) Size() int64  { return int64(len(r.data)) }
func (r *ramDisk) Flush() error { return nil }
func (r *ramDisk) Close() error { return nil }

func Example() {
	ctx, stop := signal.NotifyContext(context.Background(),
		syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	params := ublk.DefaultParams(&ramDisk{data: make([]byte, 1<<30)})
	params.VolatileCache = false // RAM: a completed write is as durable as it gets

	// Cancellation requests a graceful stop; shutdown errors need attention.
	dev, err := ublk.CreateAndServe(ctx, params, nil)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("serving %s", dev.Path)
	select {
	case <-dev.Done():
		if err := dev.Err(); err != nil {
			log.Printf("serving: %v", err)
		}
	case <-ctx.Done():
		if err := dev.Stop(); err != nil {
			log.Printf("stop device %d: %v", dev.ID, err)
		}
	}
	if err := dev.Close(); err != nil {
		log.Print(err)
	}
}

// Example_recovery configures a device for reissue and finds it after a restart.
func Example_recovery() {
	const myTag uint64 = 1234
	backend := ublk.NewMockBackend // Replace with a persistent backend across restarts.
	ctx := context.Background()
	params := ublk.DefaultParams(backend(1 << 20))
	params.Recovery = ublk.RecoveryReissue
	params.Tag = myTag
	dev, err := ublk.CreateAndServe(ctx, params, nil)
	if err != nil {
		log.Fatal(err)
	}
	// Detach leaves the device available to the next server.
	if err := dev.Detach(); err != nil {
		log.Fatal(err)
	}
	if err := dev.Close(); err != nil {
		log.Fatal(err)
	}
	ids, err := ublk.FindDevices(myTag)
	if err != nil {
		log.Fatal(err)
	}
	if len(ids) != 1 {
		log.Fatal("expected one matching device")
	}
	dev, err = ublk.Recover(ctx, ids[0], ublk.DefaultParams(backend(1<<20)), nil)
	if err != nil {
		log.Fatal(err)
	}
	defer dev.Close()
}

// ExampleHandlerFunc shows a raw handler that rejects unsupported operations.
func ExampleHandlerFunc() {
	backend := ublk.NewMockBackend(1 << 20)
	var handler ublk.Handler = ublk.HandlerFunc(func(r *ublk.Request) {
		switch r.Op {
		case ublk.OpRead:
			n, err := backend.ReadAt(r.Data, r.Offset)
			r.CompleteN(n, err)
		case ublk.OpWrite:
			n, err := backend.WriteAt(r.Data, r.Offset)
			r.CompleteN(n, err)
		case ublk.OpFlush:
			r.Complete(backend.Flush())
		default:
			r.Complete(syscall.EOPNOTSUPP)
		}
	})
	params := ublk.DefaultParams(nil)
	params.Handler = handler
	params.Size = backend.Size()
	dev, err := ublk.CreateAndServe(context.Background(), params, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer dev.Close()
}

func ExampleNewMockBackend() {
	backend := ublk.NewMockBackend(512)
	_, _ = backend.WriteAt([]byte("hello"), 0)
	buf := make([]byte, 5)
	_, _ = backend.ReadAt(buf, 0)
	fmt.Println(string(buf))
	// Output: hello
}
