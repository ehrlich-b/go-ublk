---
title: "API additions on main"
linkTitle: "API on main"
description: "Exported names added since v0.3.0: dispatch modes, non-blocking declarations and feature explanation."
weight: 42
---

> [!IMPORTANT]
> Everything on this page is **on main, not in v0.3.0**. `go get ublk.ehrlich.dev/go-ublk` installs v0.3.0, where code using these names does not compile. To try them, run `go get ublk.ehrlich.dev/go-ublk@main`.

The rest of the API is documented on [pkg.go.dev](https://pkg.go.dev/ublk.ehrlich.dev/go-ublk) and in [Lifecycle](/go-ublk/lifecycle/), [Writing a backend](/go-ublk/backends/) and [Configuration](/go-ublk/configuration/).

## Dispatch modes

`type DispatchMode uint8` selects how a queue calls your backend or handler. Set it in `DeviceParams.Dispatch`.

| Constant | What the queue does |
|---|---|
| `DispatchGoroutine` | Starts a goroutine for each request. This is the default, and the behavior of v0.3.0 |
| `DispatchPool` | Reuses `QueueDepth` worker goroutines per queue |
| `DispatchAuto` | Calls a handler that declares itself non-blocking inline on the queue's I/O thread; anything else gets a goroutine per request |
| `DispatchAdaptive` | Like `DispatchAuto`, but inline only when exactly one request is ready and no handler is in flight; crowded batches get goroutines |

Three other settings come first:

- `DeviceParams.Inline` takes precedence over `Dispatch`.
- Zero-copy file operations (`EnableZeroCopy`) are served in the kernel, so no dispatch mode applies to them.
- User-copy devices keep goroutine dispatch under `DispatchAuto` and `DispatchAdaptive`.

<!-- go: context=backend -->
```go
params := ublk.DefaultParams(backend)
params.Dispatch = ublk.DispatchPool
```

## Declaring that nothing blocks

`type NonBlockingDeclarer interface` has one method, `NonBlocking() bool`. A `Backend` or `Handler` that returns true promises that every operation (read, write, flush, discard, FUA and integrity) returns promptly, without waiting for external I/O or for a request to complete. It is read once, when a queue's engine is created. Only `DispatchAuto` and `DispatchAdaptive` use it.

With a `Backend`, the observer must declare the same, because it runs on the same thread. The built-in metrics observer does. `NoOpObserver.NonBlocking` and `MetricsObserver.NonBlocking` return true.

> [!WARNING]
> A wrong `true` can stall a queue for good: the thread that would deliver the completion is the one your code is blocking.
>
> Embedding `ublk.NoOpObserver` in your own observer also inherits `NonBlocking() == true`. If your observer logs, locks or does I/O, define `NonBlocking() bool` on it and return false.

<!-- go: context=decls -->
```go
type ramBackend struct{ ublk.Backend }

// NonBlocking says every call returns without waiting for anything.
func (ramBackend) NonBlocking() bool { return true }

func serveInlineWhenSafe(backend ublk.Backend) ublk.DeviceParams {
	params := ublk.DefaultParams(ramBackend{backend})
	params.Dispatch = ublk.DispatchAuto
	return params
}
```

The wrapper above hides the backend's optional interfaces (discard, FUA and so on); embed the concrete type instead when it has them, and only make the promise when your backend keeps it.

## Explaining feature negotiation

`func ExplainFeatures(requested, supported uint64, known bool) FeatureExplanation` applies the flag negotiation that device creation uses to a feature report you supply. It does not touch the host. `supported` counts only when `known` is true. The bits are the kernel's `UBLK_F_*` flags.

`type FeatureExplanation struct` has these fields:

| Field | Meaning |
|---|---|
| `Requested uint64` | The flags asked for |
| `Effective uint64` | The flags a device would get; zero when negotiation refuses |
| `Missing uint64` | Requested flags a known report lacks |
| `Unknown uint64` | Requested flags that cannot be judged because the report is unknown |
| `Conflict string` | The rule two requested flags break, if any |

<!-- go: context=statements run=mock -->
```go
// Bit 1<<0 is UBLK_F_SUPPORT_ZERO_COPY. A known report without it:
explanation := ublk.ExplainFeatures(1<<0, 0, true)
if explanation.Missing != 0 {
	fmt.Printf("kernel lacks flags %#x\n", explanation.Missing)
}
```
