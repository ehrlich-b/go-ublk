# Structured errors

`*ublk.Error` carries a high-level `Code`, optional `Errno`, operation and other context. Match a category with `ublk.IsCode(err, code)` or `errors.Is(err, sentinel)`. The sentinel comparison uses the code, not the message or operation. The following table is generated from the executable external-package cases in `error_reference_test.go`; after changing the cases, run `python3 scripts/docs/check-errors.py --write` and check the result with the same command without `--write`.

<!-- error-reference:start -->
| Code | Value | Sentinel |
| --- | --- | --- |
| `ErrCodeNotImplemented` | `not implemented` | `ErrNotImplemented` |
| `ErrCodeDeviceNotFound` | `device not found` | `ErrDeviceNotFound` |
| `ErrCodeDeviceBusy` | `device busy` | `ErrDeviceBusy` |
| `ErrCodeInvalidParameters` | `invalid parameters` | `ErrInvalidParameters` |
| `ErrCodeKernelNotSupported` | `kernel does not support ublk` | `ErrKernelNotSupported` |
| `ErrCodePermissionDenied` | `permission denied` | `ErrPermissionDenied` |
| `ErrCodeInsufficientMemory` | `insufficient memory` | `ErrInsufficientMemory` |
| `ErrCodeIOError` | `I/O error` | `ErrIOError` |
| `ErrCodeTimeout` | `timeout` | `ErrTimeout` |
| `ErrCodeDeviceOffline` | `device offline` | `ErrDeviceOffline` |
<!-- error-reference:end -->

`ublk.IsErrno` checks the `Errno` field of a structured error. A plain `syscall.Errno` is not structured, so `IsErrno(syscall.EBUSY, syscall.EBUSY)` is false, although `errors.Is` matches it. `WrapError` maps known errno values to codes, records the errno, and retains the original cause; unknown errno values map to `ErrCodeIOError`. `NewError` does not infer an errno. A zero errno means none is recorded, and `IsErrno` compares the field literally, including zero.

Both predicates follow ordinary wrappers and search each branch of `errors.Join`. They inspect only the first structured error in each branch: a structured outer error hides a different structured inner error from these predicates. `errors.Is` traverses the full error tree and can still find that inner sentinel or errno. `errors.As` returns the first matching structured error, not every joined cause. `WrapError` copies the first structured error found by `errors.As` when wrapping an existing chain; its inner chain remains available to `errors.Is`. Nil input does not match either predicate, and `WrapError` returns nil. The executable example in `error_reference_test.go` demonstrates joined classifications using only the public package.
