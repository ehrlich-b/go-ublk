---
title: "Pinned source installation"
weight: 11
---

## Version boundary

Edition **2026-10-23** documents go-ublk source
**b04d520a3f0fb6e4ddd825d52d78776f594a43a1**. Existing release notes describe
v0.2.0; this snapshot also contains the later offline compression and snapshot
examples. Use the SHA when reproducing this lesson, rather than assuming a tag
has the same files. The source of truth for dependencies is go.mod and go.sum:
Go language minimum **1.25**, `golang.org/x/sys` **v0.28.0**. A Go toolchain version
is separate from the language minimum.

## Reproduce a source build

Obtain the repository from its [canonical project](https://github.com/ehrlich-b/go-ublk),
check out the full SHA above in a dedicated checkout, and confirm a clean tree.
To reproduce this build, use Go **1.27.3**:

```sh
git rev-parse HEAD
go version
go mod verify
env CGO_ENABLED=0 go build -p 2 ./...
go test -p 2 -count=1 ./examples/ublk-loop ./examples/ublk-mem ./examples/ublk-snapshot
```

The pinned historical SHA above predates the module-path move and declares
the previous GitHub module path. Current source declares
`ublk.ehrlich.dev/go-ublk`, with source on [GitHub](https://github.com/ehrlich-b/go-ublk).
The first published vanity tag is [v0.3.0](https://github.com/ehrlich-b/go-ublk/releases/tag/v0.3.0), for the new path. Update all application imports together when migrating, then
record the resolved version and checksums in go.mod/go.sum.
## Before real-device installation

Linux must provide ublk and io_uring, and the caller must have the appropriate
permission for the selected mode. Module availability, security policy and
feature negotiation are separate checks. The offline build works without any
of them and proves none of them. Read [compatibility](/go-ublk/source-compatibility/)
and the [real-device checklist](/learn/walkthrough/#guest-handoff-requirements-still-to-execute).
No module loading or device installation is part of these instructions.
