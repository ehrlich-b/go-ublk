//go:build conformance

package main

/*
#cgo LDFLAGS: -lgoublkfake
#include <stdint.h>
int32_t goublk_open(void);
void goublk_close(void);
int32_t goublk_ctrl(uint32_t op, const void *cmd, int32_t *modelled);
int64_t goublk_char_size(void);
*/
import "C"

import (
	"context"
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/queue"
	"ublk.ehrlich.dev/go-ublk/internal/testkernel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

// The fake driver is lib-ublk's, one per process. It lives from the first
// control ring until the device is deleted and the last ring is closed.
var fake struct {
	sync.Mutex
	open    bool
	rings   int
	deleted bool
}

// trace prints every command sent to the fake, for comparing two servers.
var trace = os.Getenv("GOUBLK_CONFORMANCE_TRACE") != ""

func init() {
	testkernel.Install(testkernel.Kernel{
		Controller: func() (*ctrl.Controller, error) { return ctrl.NewFakeController(newCtrlRing, nil) },
		Queue: func(cfg queue.QueueConfig) (*queue.Queue, error) {
			return queue.NewFakeQueue(cfg, func(entries uint32) (queue.Ring, error) { return newIORing(cfg, entries) })
		},
		OpenChar:  openChar,
		CloseChar: unix.Close,
	})
}

// openChar stands in for /dev/ublkcN with a memfd holding the descriptors.
func openChar(string) (int, error) {
	fd, err := unix.MemfdCreate("ublkc", unix.MFD_CLOEXEC)
	if err != nil {
		return -1, err
	}
	// The conformance runner limits file sizes to 256 KiB: size it exactly.
	if err := unix.Ftruncate(fd, int64(C.goublk_char_size())); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

type ctrlRing struct{ uring.Ring }

func newCtrlRing() (uring.Ring, error) {
	fake.Lock()
	defer fake.Unlock()
	if !fake.open {
		if rc := C.goublk_open(); rc != 0 {
			return nil, syscall.Errno(-rc)
		}
		fake.open = true
	}
	fake.rings++
	return ctrlRing{}, nil
}

func (ctrlRing) Close() error {
	fake.Lock()
	defer fake.Unlock()
	fake.rings--
	if fake.rings == 0 && fake.deleted {
		C.goublk_close()
	}
	return nil
}

type result int32

func (r result) Value() int32     { return int32(r) }
func (r result) UserData() uint64 { return 0 }
func (r result) Error() error {
	if r < 0 {
		return syscall.Errno(-r)
	}
	return nil
}

func (r ctrlRing) SubmitCtrlCmd(op uint32, cmd *uapi.UblksrvCtrlCmd, ud uint64) (uring.Result, error) {
	return r.SubmitCtrlCmdContext(context.Background(), op, cmd, ud)
}

func (ctrlRing) SubmitCtrlCmdContext(ctx context.Context, op uint32, cmd *uapi.UblksrvCtrlCmd, _ uint64) (uring.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fake.Lock()
	defer fake.Unlock()
	var modelled C.int32_t
	rc := C.goublk_ctrl(C.uint32_t(op), unsafe.Pointer(cmd), &modelled)
	// Say so: the fake answers these 0 without doing anything.
	if modelled == 0 {
		fmt.Fprintf(os.Stderr, "lib-ublk's fake driver has no command %#x\n", op)
	}
	if trace {
		fmt.Fprintf(os.Stderr, "CTL %#x % x -> %d\n", op, unsafe.Slice((*byte)(unsafe.Pointer(cmd)), 32), rc)
	}
	if rc == 0 && op == uapi.UBLK_U_CMD_DEL_DEV {
		fake.deleted = true
	}
	return result(rc), nil
}
