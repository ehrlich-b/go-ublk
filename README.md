# go-ublk

For device-free source checks and fresh consumer/demo verification, run
`nice -n 10 python3 -B scripts/offline_acceptance.py --output ../offline-evidence-001`
or `make offline-acceptance OFFLINE_OUT=../offline-evidence-001` from a clean
committed checkout. See [offline acceptance](docs/OFFLINE_ACCEPTANCE.md)
for prerequisites, retained evidence and outstanding release/kernel/durability gates.

A Go library for building Linux block devices in userspace with
[ublk](https://docs.kernel.org/block/ublk.html). Pure Go: its io_uring and ublk
bindings use `golang.org/x/sys` only — no cgo, no liburing — so it builds with
`CGO_ENABLED=0`.

ublk is like FUSE, but for block devices: the kernel forwards block I/O to your
process over io_uring, you serve it, and `/dev/ublkbN` behaves like any disk.

**Documentation: [ublk.ehrlich.dev](https://ublk.ehrlich.dev)** — a guide to ublk
itself and the go-ublk reference.

## Features

- **Backends** as `ReadAt`/`WriteAt`/`Flush` (plus optional discard, write-zeroes,
  FUA and integrity interfaces), or a raw `Handler` that sees every operation and
  flag and can complete requests from any goroutine.
- **Concurrent by default**: each request runs on its own goroutine, so a
  latency-bound backend (network, object storage) keeps every queue full.
- **User recovery**: devices survive their server. A crashed or upgraded server
  hands the device to a new process (`Detach`, `Recover`); with `RecoveryReissue`
  no error reaches the application. Tested under systemd with a mounted
  filesystem.
- **Zero copy** for file-backed devices: data moves between the request and the
  file with io_uring fixed buffers, never through Go memory. Also shared-memory
  zero copy (`SHMEM_ZC`).
- **The whole kernel interface** as of Linux 7.3-rc5: every control command,
  feature and parameter block — batch I/O, zoned devices, integrity metadata
  (T10-DIF), user copy, unprivileged devices, online resize, safe stop, and the
  rest. Features are negotiated with the kernel; a missing one is an error, never
  a silently weaker device.
- **Production lifecycle**: graceful stop that drains in-flight I/O, `Done`/`Err`
  supervision, context-triggered stop attempts, systemd units with correct
  mount ordering.

## Quick start

**Unrun kernel/guest example.** The offline documentation check does not execute this recipe.

```go
package main

import (
	"context"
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

func main() {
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
```

**Unrun kernel/guest example.** The offline documentation check does not execute this recipe.

```sh
sudo modprobe ublk_drv
go build -o ramdisk . && sudo ./ramdisk
# elsewhere: sudo mkfs.ext4 /dev/ublkb0 && sudo mount /dev/ublkb0 /mnt
```

Survive restarts with recovery:

**Unrun kernel/guest example.** The offline documentation check does not execute this recipe.

```go
params.Recovery = ublk.RecoveryReissue // in-flight I/O is reissued to the next server
params.Tag = myTag                     // find the device again after a restart
// ... later, in the new process:
ids, _ := ublk.FindDevices(myTag)
dev, err := ublk.Recover(ctx, ids[0], ublk.DefaultParams(backend), nil)
```

The [examples](examples/) are complete servers on the public API: `ublk-mem` (RAM,
optionally compressed) and `ublk-loop` (a file, with `-zero-copy` and
`-recovery`), plus [systemd units](examples/systemd/) that keep the device and its
mount across crashes and upgrades.

For an offline playground, [time-travel RAM](examples/ublk-snapshot/) freezes a
16 MiB disk, forks two writable histories and shows their colored block diffs
and page-sharing counters. Run `make demo-snapshots`, then open
`build/snapshots/diff.html`. It needs no ublk device or privileges; all disk
contents are ephemeral.

## Creation, lifetime and cancellation

This guide describes the experimental, unreleased candidate based on `3b2cb38` and its
public `CreateContext` API. Historical device and kernel results in this tree
retain their original source identities; they do not qualify this source or a
later candidate. Current device, kernel matrix and lifecycle qualification
remain outstanding and require a suitable test host.

Choose the entry point for the ownership you need:

- `Create(params, options)` creates but does not start a device. It uses a
  background creation context and ignores `Options.Context` for creation.
- `CreateContext(ctx, params, options)` creates without starting; it passes the
  selected context to feature discovery, ADD_DEV and SET_PARAMS. A nil `ctx`
  means `context.Background()`.
- `CreateAndServe(ctx, params, options)` creates and then starts the device;
  the selected context also controls its serving lifetime. A nil `ctx` means
  `context.Background()`.

For `CreateContext` and `CreateAndServe`, a non-nil `Options.Context` replaces
`ctx`, even if one is already cancelled. Avoid setting both unless that override
is intentional. `Create` ignores it during creation; a later `Start` uses the
context passed directly to `Start`. `CreateContext`'s creation context does not
supervise a subsequent `Start`: use a separate serving context when desired.
Validation runs first, including backend validation, so invalid parameters are
reported even if the selected context is already cancelled. After validation,
cancellation is checked before opening the controller; cancellation during
validation is therefore also observed before controller open.

The following example accepts an application backend in `params` (for example,
`ublk.DefaultParams(myBackend)`). Complete imports and device-free consumer tests
are in [the external consumer example](examples/create-context/consumer.go).
The caller retains the returned error: `errors.As` can still recover the receipt
for later observation or retry. `errors.Is` still identifies cancellation and
any observed cleanup errors, including a failed attempt followed by a successful
retry. A separate bounded caller context controls waiting, not the cleanup
operation itself. The example retries a completed failed deletion once; a pending
operation is never retried as if it had failed.

<!-- begin creation example -->
```go
func Serve(serveCtx context.Context, params ublk.DeviceParams) error {
	createCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	dev, err := ublk.CreateContext(createCtx, params, nil)
	cancel() // This deadline was for creation, not the serving lifetime.
	if err != nil {
		// Never wait using the cancelled creation context.
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		return CreationFailure(cleanupCtx, err)
	}
	// The caller owns dev even if Start fails. Report cleanup errors too.
	defer func() {
		if err := dev.Close(); err != nil {
			log.Printf("close device %d: %v", dev.ID, err)
		}
	}()
	if err := dev.Start(serveCtx); err != nil {
		return fmt.Errorf("start device %d: %w", dev.ID, err)
	}
	select {
	case <-dev.Done():
		return dev.Err()
	case <-serveCtx.Done():
		// The context watcher discards Stop errors, so attempt and check it here.
		if err := dev.Stop(); err != nil {
			return fmt.Errorf("stop device %d: %w", dev.ID, err)
		}
		return dev.Err()
	}
}

// CreationFailure preserves the creation error and reports receipt outcomes.
// cleanupCtx belongs to the caller and must be independent of creation.
func CreationFailure(cleanupCtx context.Context, err error) error {
	cause := fmt.Errorf("create: %w", err)
	var creation *ublk.CreationError
	if !errors.As(err, &creation) || creation.Cleanup == nil {
		return cause // No receipt: do not infer the stage from cancellation alone.
	}
	result, waitErr := creation.Cleanup.Wait(cleanupCtx)
	// Keep the failed attempt's cause even if the retry succeeds.
	cleanupErr := result.Err
	if waitErr == nil && result.State == ublk.CreationCleanupFailed {
		result, waitErr = creation.Cleanup.Retry(cleanupCtx)
		cleanupErr = errors.Join(cleanupErr, result.Err)
	}
	var disposition string
	switch result.State {
	case ublk.CreationCleanupPending:
		disposition = "cleanup pending; device state remains uncertain"
	case ublk.CreationCleanupNoDevice:
		disposition = "cleanup complete; ADD created no device"
	case ublk.CreationCleanupDeleted:
		disposition = "cleanup complete; device deleted"
	case ublk.CreationCleanupFailed:
		disposition = "cleanup failed; retain receipt for a later retry"
	default:
		disposition = "unknown cleanup state; retain receipt"
	}
	return errors.Join(cause, errors.New(disposition), cleanupErr, waitErr)
}

```
<!-- end creation example -->

For other errors use `errors.Is` for a known sentinel or errno and `errors.As`
for a public `*ublk.Error`; not every creation error is a structured `*ublk.Error`.
A context error alone does not identify the stage or prove no command was submitted.

| Outcome | Device and ownership | What the caller should do |
| --- | --- | --- |
| Validation fails, or valid parameters meet an already-cancelled selected context before controller open | No ADD was submitted; validation takes precedence. | Correct parameters or context and inspect the error. |
| Failure before ADD submission | No device was added by this call. | Diagnose the error; do not infer the stage from cancellation alone. |
| Creation fails with a `*ublk.CreationError` | No `Device` is returned. Its `Cleanup` receipt retains ownership across controller close. | Preserve the original error, inspect `Result`, and use `Wait` with a separate caller context. A wait deadline does not cancel cleanup. |
| Receipt is `CreationCleanupPending` | ADD, SET or deletion may still be in flight, or its result may be permanently unobservable. `Err` may contain a transport cause. | Retain the receipt and reconcile with deployment-specific procedures. Do not claim deletion, guess an auto-assigned ID, or blindly recreate. A timeout is not a completed failed deletion. |
| Receipt is `CreationCleanupNoDevice` | The ADD completed without creating a device; `Err` reports its cause. | Preserve and diagnose the cause. |
| Receipt is `CreationCleanupDeleted` | Cleanup completed and deleted the device. | Preserve the creation error; this receipt confirms cleanup. |
| Receipt is `CreationCleanupFailed` | A deletion attempt completed with an error; the receipt retains ownership. | Preserve the cleanup error and call `Retry` with a separate caller context when appropriate. Reinspect its result; a retry can become pending. |
| `Create` or `CreateContext` succeeds | Caller owns the returned, not-yet-serving `Device`. | Call `Start(servingCtx)` when ready; call `Close` even after a Start error and check its error. |
| `CreateAndServe` succeeds | Caller owns the returned running `Device`. | Supervise `Done`/`Err` and cancellation separately. The cancellation watcher discards Stop errors; explicitly call `Stop` and check its error. Call `Close` and check its error; failures can leave the device running or registered. |
| `CreateAndServe` creates but `Start` fails | No `Device` is returned; it attempts `Close` and returns the Start error, discarding the Close error. | Reconcile possible remaining state; this error does not prove deletion. Use `CreateContext` and `Start` separately when close errors must be observed. |

A receipt is not guaranteed for every error. Do not assume an error without one
proves absence when the submission stage is unknown. Detached devices are a
special case: `Close` releases the local handle and leaves the kernel device for
recovery. Fake-adapter tests do not qualify real transport or kernel behavior.

Check the snippet and compile and run a separate consumer offline with
`python3 scripts/docs/check-create-context.py`. The consumer's preflight tests
use no device; receipt cases use a fake controller in the public API tests.

## Requirements

- Linux 6.4 or newer with `ublk_drv` (`modprobe ublk_drv`); newer features need
  newer kernels and are reported by `ublk.Probe()`. Some distributions disable
  io_uring by default (`kernel.io_uring_disabled` on RHEL 10).
- Root or `CAP_SYS_ADMIN`, or unprivileged devices with the udev rule in
  [`examples/ublk-chown`](examples/ublk-chown/).
- Go 1.25.

## Testing

Try the compressed RAM backend without a device or root: `make demo-compression`.
Open `build/compression-demo/index.html` for the interactive chunk map; the adjacent
JSON records shadow verification, payload, allocation and backend timing.
See the [offline compression lab](examples/README.md#compression-lab--offline-without-root).

Unit tests run anywhere Linux runs (`make test-unit`, `make test-race`), including
a fake-kernel model of the ublk driver that the queue engine is tested and fuzzed
against (`make test-uapi-fuzz`). `ublk-suite` (`make suite`) is a real-kernel
conformance suite — data integrity, every feature, crash recovery, teardown under
load, chaos — and the [kernel matrix](test/matrix/) boots it under dozens of
mainline and distribution kernels. Results are on the
[compatibility page](https://ublk.ehrlich.dev/reference/matrix/).

## Source-edition lessons

The source-edition tutorial starts at `site/content/learn/_index.md`; separate
go-ublk and lib-ublk sections state verified contracts and unresolved source gaps.
Run `make desk-docs-check DOCS_SCOPE=go-ublk` with the pinned tools; `make desk-tutorial-check`
reports the outstanding disposable-guest journey. See the validation page for coverage.

## License

MIT

An explicit `DeviceParams.Size` with a backend may expose a prefix of its
reported capacity; it must be nonnegative and no larger than `Backend.Size()`.
Grow the backend before calling `Resize`. The library checks the reported
capacity at creation, recovery, and resize, but cannot prevent a backend from
later shrinking or misreporting its capacity.
