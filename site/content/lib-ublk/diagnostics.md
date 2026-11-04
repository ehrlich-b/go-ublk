---
title: "Diagnostics"
weight: 40
---

Keep the original negative errno, operation, state, kernel feature flags, accepted geometry, source revision and kernel configuration with a report. The header exposes `ublk_ctrl_get_diagnostic` and `ublk_device_get_diagnostic` for control and device diagnostics. Raw feature flags describe the kernel, not necessarily supported library modes.

`-EINVAL` indicates malformed input; check record size, version, reserved fields and geometry. `-EOPNOTSUPP` indicates an unsupported capability. Permission and transport errors are not evidence that a feature is absent. A timeout does not cancel a command: retain kernel-visible storage and use the appropriate control or device reconcile call before another mutation. Do not blindly retry add or delete.

A stop failure requires keeping queue owners and memory alive until the outcome is reconciled and drained. Unexpected pump errors must reach supervision. Consult the [header](https://gitlab.com/ehrlich-b/lib-ublk/-/blob/6979ffb90f22aaf16d6d52b93adfdc48e5512d41/src/ublk.h) for exact fields and return contracts, and [qualification](/lib-ublk/compatibility/) to distinguish a historical pass from your own environment.
