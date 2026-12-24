---
title: "Release and migration"
weight: 50
---

lib-ublk is not public yet. ABI 0.2 is experimental, with no stability promise until the planned 1.0 gate. Pin the library and bindings together, record the revision and rebuild consumers when updating. Query `ublk_abi_version` and compare the installed header and release notes before switching. Versioned records support documented prefixes, but this is not a promise that experimental ABI changes will be compatible.

Exercise creation, accepted geometry, I/O and shutdown on each target kernel and binding in a disposable environment. Include timeout reconciliation and failed startup, not just a successful read. Keep the old artifact and a rollback plan. RAM and null examples cannot validate persistence or recovery. For existing go-ublk applications, the Go binding uses cgo and a native library; map ownership and queue-thread rules explicitly rather than assuming the pure Go API carries over.

The [qualification record](/lib-ublk/compatibility/) and [current kernel results](/status/) identify the revisions and configurations tested.
