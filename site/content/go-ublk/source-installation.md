---
title: "Source installation"
weight: 11
---

## Version boundary

The latest release is **v0.3.0**, tagged 2026-11-01. `main` is ahead of it; the
[release notes](/go-ublk/releases/) say how. The source of truth for
dependencies is go.mod and go.sum: Go language minimum **1.25**,
`golang.org/x/sys` **v0.28.0**. A Go toolchain version is separate from the
language minimum.

## Reproduce a source build

Clone the [canonical project](https://github.com/ehrlich-b/go-ublk), check out
the tag or commit you intend to run, and confirm a clean tree. The offline
documentation checks use Go **1.27.3**. For the released code, run
`git checkout v0.3.0` first:

```sh
git rev-parse HEAD
go version
go mod verify
env CGO_ENABLED=0 go build -p 2 ./...
go test -p 2 -count=1 ./examples/ublk-loop ./examples/ublk-mem ./examples/ublk-snapshot
```

v0.1.0 and v0.2.0 declare the previous GitHub module path. v0.3.0 and `main`
declare `ublk.ehrlich.dev/go-ublk`. Update all application imports together when
migrating, then record the resolved version and checksums in go.mod/go.sum.

## Before real-device installation

Linux must provide ublk and io_uring, and the caller must have the appropriate
permission for the selected mode. Module availability, security policy and
feature negotiation are separate checks. The offline build works without any
of them and proves none of them. Read [compatibility](/go-ublk/source-compatibility/)
and the [real-device checklist](/learn/walkthrough/#guest-handoff-requirements-still-to-execute).
No module loading or device installation is part of these instructions.
