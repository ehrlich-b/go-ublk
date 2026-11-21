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

Obtain the repository from its [canonical project](https://gitlab.com/ehrlich-b/go-ublk),
check out the full SHA above in a dedicated checkout, and confirm a clean tree.
Use Go **1.27.3** for the exact documentation check. These are source commands;
none creates a kernel device:

```sh
git rev-parse HEAD
nice -n 10 go version
nice -n 10 go mod verify
nice -n 10 env CGO_ENABLED=0 go build -p 2 ./...
nice -n 10 go test -p 2 -count=1 ./examples/ublk-loop ./examples/ublk-mem ./examples/ublk-snapshot
```

The pinned historical SHA above predates the module-path move and declares
the previous GitHub module path. Current source declares
`ublk.ehrlich.dev/go-ublk`, served from [GitLab](https://gitlab.com/ehrlich-b/go-ublk).
The first published vanity tag is [v0.3.0](https://gitlab.com/ehrlich-b/go-ublk/-/tags/v0.3.0), checked 2026-11-14; do not request an older tag under
the new path. Update all application imports together when migrating, then
record the resolved version and checksums in go.mod/go.sum. A local replacement
can test a source checkout but does not prove public module installation.
No public module-resolution success is asserted by this source-build lesson.

## Documentation toolchain

The check lock is `scripts/desk/toolchain.json`. Hugo **0.134.3** (standard Linux
amd64 binary) builds the existing site. Its release archive SHA-256 is
`067a2591eb54af7a1021bdda65a120fac72ed54e975a7368c2b661d762131ed7`.
Download from the [Hugo v0.134.3 release](https://github.com/gohugoio/hugo/releases/tag/v0.134.3)
and verify the archive against the release checksums before extracting. Pass its
path via HUGO; the check never installs a tool or fetches an unpinned version.
Python **3.13.5** runs the build/link/inventory scripts. The tool versions are
checked before work starts; mismatch is a failure with the expected version.

## Before real-device installation

Linux must provide ublk and io_uring, and the caller must have the appropriate
permission for the selected mode. Module availability, security policy and
feature negotiation are separate checks. The offline build works without any
of them and proves none of them. Read [compatibility](/go-ublk/source-compatibility/)
and the [guest handoff](/learn/walkthrough/#guest-handoff-requirements-still-to-execute).
No module loading or device installation is part of these instructions.
