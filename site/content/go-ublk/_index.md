---
title: "go-ublk"
navTitle: "go-ublk"
description: "A Go library for Linux ublk block devices. Pure Go: no cgo, no liburing, builds with CGO_ENABLED=0."
weight: 20
---

go-ublk is a library for serving Linux block devices from Go. You implement a `Backend`, an interface shaped like `io.ReaderAt` and `io.WriterAt` plus `Size`, `Flush` and `Close` — or a raw request `Handler` — and the library does the rest: it negotiates features and speaks the ublk control protocol on `/dev/ublk-control`, runs an I/O thread with its own io_uring per hardware queue on `/dev/ublkcN`, runs your backend concurrently, keeps the device alive across server restarts if you ask, and tears it down in the order the kernel needs.

Try the device-free [snapshot quick start](https://gitlab.com/ehrlich-b/go-ublk#quick-start) and read the [comparison](https://gitlab.com/ehrlich-b/go-ublk/-/blob/main/docs/COMPARISON.md). Benchmark methodology and evidence requirements are on the [performance page](/go-ublk/performance/).

## Install

From your application's Go module directory, add the public dependency:

**v0.3.0 is tagged publicly on [GitLab](https://gitlab.com/ehrlich-b/go-ublk/-/tags/v0.3.0)**. The tag and direct public module resolution were checked on 2026-11-14; the offline check below exercises a local checkout separately.

```sh
go get ublk.ehrlich.dev/go-ublk@v0.3.0
```

### Offline import lesson

From the root of a local go-ublk checkout (obtained with the clone command in
[The example servers](/go-ublk/getting-started/#the-example-servers)), the following
checks an import using that checkout. Its expected result is independent of public
module availability.

```sh
# Run from this source checkout; this is a local import test, not a public install.
source_root=$(pwd)
out=${DOCS_EXAMPLE_OUT:-../docs-output}
mkdir -p "$out"
client=$(mktemp -d "$out/client.XXXXXX")
cd "$client"
go mod init example.com/offline-client
go mod edit -replace="ublk.ehrlich.dev/go-ublk=$source_root"
go get ublk.ehrlich.dev/go-ublk@v0.0.0
printf '%s\n' 'package main' 'import("fmt"; ublk "ublk.ehrlich.dev/go-ublk")' 'func main(){fmt.Println("offline import:", ublk.OpFlush)}' > main.go
go run -p 2 .
```

Expected output ends with `offline import: FLUSH`. The dependency uses the current
checkout through an explicit local replacement; this does not test public installation.

It is written entirely in Go. The io_uring setup, the submission and completion rings, the memory barriers and the ublk UAPI structures are implemented in the module on top of `golang.org/x/sys/unix`, so a binary builds with `CGO_ENABLED=0` and cross-compiles like any other Go program. API documentation is on [pkg.go.dev](https://pkg.go.dev/ublk.ehrlich.dev/go-ublk).

**It is a library.** The deliverable is the public API; storage backends belong to the program that imports it. The two programs in [`examples/`](https://gitlab.com/ehrlich-b/go-ublk/-/tree/main/examples), a RAM disk and a losetup-style file exporter, exist to prove that contract and use nothing outside the public API.

> [!NOTE]
> Kernel feature support, a published tag and real-kernel qualification are separate facts. The [compatibility matrix](/reference/matrix/) records historical source revisions; it does not qualify every later commit. See [release boundaries](/go-ublk/releases/) and [Testing and compatibility](/go-ublk/testing/). The API is pre-1.0 and may still change. Read [Deployment](/go-ublk/deployment/) before running it under a filesystem that matters.

## Start with the source edition

Read [why choose go-ublk](/go-ublk/pitch/), the [pinned installation](/go-ublk/source-installation/),
[API/ownership contracts](/go-ublk/contracts/), [kernel compatibility](/go-ublk/source-compatibility/),
[diagnostics](/go-ublk/source-operations/), [migration](/go-ublk/source-migration/) and
[benchmark method](/go-ublk/performance/). The [walkthrough](/learn/walkthrough/)
reuses the shipped loop, compression and snapshot examples. Its real-device portion
remains INCOMPLETE; see [validation coverage](/learn/validation/).
