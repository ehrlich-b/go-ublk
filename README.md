# go-ublk

go-ublk is a pure Go library for serving Linux block devices from a userspace
backend using [ublk](https://docs.kernel.org/block/ublk.html) and io_uring.
Implement a backend or request handler to supply storage; no cgo or liburing is
needed. Source: [GitHub](https://github.com/ehrlich-b/go-ublk).

The latest release is **v0.3.0**, tagged November 1, 2026:

```sh
go get ublk.ehrlich.dev/go-ublk@v0.3.0
```

The source on `main` is ahead of that release; the
[release notes](https://ublk.ehrlich.dev/go-ublk/releases/) say what differs.

lib-ublk, a companion C ABI with bindings for other languages, is not public yet.

**Benchmarks:** [method and evidence requirements](https://ublk.ehrlich.dev/go-ublk/performance/) and the [measured October 10, 2026 ladder](https://ublk.ehrlich.dev/reference/benchmarks/), which declares no winner.

## Quick start

With Go 1.25 on Linux, try the offline snapshot playground from a checkout:

```sh
 git clone https://github.com/ehrlich-b/go-ublk.git
 cd go-ublk
 go version
 mkdir -p /tmp/go-ublk-demo
 nice -n 10 go run -p 2 ./examples/ublk-snapshot -out /tmp/go-ublk-demo
 test -s /tmp/go-ublk-demo/diff.html
 test -s /tmp/go-ublk-demo/receipt.json
 printf 'Open /tmp/go-ublk-demo/diff.html in a browser\n'
 nice -n 10 go test -p 2 ./examples/ublk-snapshot
 printf 'Snapshot playground complete\n'
```

This exercises ephemeral RAM snapshots, not a kernel block device. For actual
servers and device prerequisites, see [getting started](https://ublk.ehrlich.dev/go-ublk/getting-started/).

## Serving a RAM device

These examples require a Linux host with ublk support and appropriate privileges.

<!-- go: run=ramdisk -->
```go
package main

import (
	"context"
	"log"
	"os/signal"
	"sync"
	"syscall"

	"ublk.ehrlich.dev/go-ublk"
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


```sh
sudo modprobe ublk_drv
go build -o ramdisk . && sudo ./ramdisk
# elsewhere: sudo mkfs.ext4 /dev/ublkb0 && sudo mount /dev/ublkb0 /mnt
```

Survive restarts with recovery:


<!-- go: context=recover -->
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
mount across crashes and upgrades. [docs/UPGRADE.md](docs/UPGRADE.md) says how to
replace a server under a live disk.

For an offline playground, [time-travel RAM](examples/ublk-snapshot/) freezes a
16 MiB disk, forks two writable histories and shows their colored block diffs
and page-sharing counters. Run `make demo-snapshots`, then open
`build/snapshots/diff.html`. It needs no ublk device or privileges; all disk
contents are ephemeral.

## Status and limits

go-ublk is pre-1.0 and its API may change. Real devices require Linux with ublk
and io_uring support and suitable privileges; feature availability varies by
kernel. The snapshot demo is volatile and proves neither device recovery nor
persistence. Kernel compatibility and release qualification have outstanding
checks; consult [testing evidence](docs/OFFLINE_ACCEPTANCE.md) and the
[compatibility matrix](https://ublk.ehrlich.dev/reference/matrix/) before deployment.

See the [comparison](docs/COMPARISON.md), [documentation](https://ublk.ehrlich.dev/),
[examples](examples/) and [license](LICENSE).

## Creation, lifetime and cancellation

`CreateContext` shipped in v0.3.0. Device and kernel results in this tree name
the source they ran against; they do not qualify later source.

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

<!-- go: context=create run=mock -->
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
	return reportCreationFailure(cleanupCtx, cause, creation.Cleanup)
}

// cleanupReceipt lets device-free examples model ownership using public results.
// The live path above always uses the receipt returned by CreateContext.
type cleanupReceipt interface {
	Wait(context.Context) (ublk.CreationCleanupResult, error)
	Retry(context.Context) (ublk.CreationCleanupResult, error)
}

func reportCreationFailure(cleanupCtx context.Context, cause error, cleanup cleanupReceipt) error {
	result, waitErr := cleanup.Wait(cleanupCtx)
	// Keep the failed attempt's cause even if the retry succeeds.
	cleanupErr := result.Err
	if waitErr == nil && result.State == ublk.CreationCleanupFailed {
		result, waitErr = cleanup.Retry(cleanupCtx)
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
| `CreateAndServe` creates but `Start` fails | No `Device` is returned; it attempts `Close` and returns the Start error joined with any Close error. | Reconcile possible remaining state; this error does not prove deletion. Inspect the joined error for cleanup failures. |

A receipt is not guaranteed for every error. Do not assume an error without one
proves absence when the submission stage is unknown. Detached devices are a
special case: `Close` releases the local handle and leaves the kernel device for
recovery. Fake-adapter tests do not qualify real transport or kernel behavior.

Check the snippet and compile and run a separate consumer offline with
`python3 scripts/docs/check-create-context.py`. The consumer's preflight tests
use no device. Named fake-receipt cases exercise the copied reporting helper
after cancellation, including failed deletion followed by retry, and check that
ownership is released only on completion. The audit also runs the archived
public API's transport-fake cancellation and receipt tests. These fake cases do
not qualify real controller or kernel behavior.
