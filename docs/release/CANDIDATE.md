# Private distribution candidate

`dl-ublk` stages a commit as a private compatibility-proxy tree and an artifact
archive. It has no publication operation. The module is now
`ublk.ehrlich.dev/go-ublk`, with GitLab as its source host. Applications must
update imports from the former GitHub module path; see [migration](../MODULE_PATH.md).
The existing v0.2.0 release is immutable. A candidate uses a commit-derived
pseudo-version, never overwrites that release, and creates no tag.

Run from a clean committed checkout, with output outside the checkout:

```sh
nice -n 10 python3 scripts/release/dl-ublk.py stage \
  --core /absolute/path/to/go \
  --deps /absolute/path/to/dependency-proxy \
  --out /absolute/path/to/new-packet
nice -n 10 python3 scripts/release/dl-ublk.py release-check --packet /absolute/path/to/new-packet
nice -n 10 python3 scripts/release/dl-ublk.py verify --packet /absolute/path/to/new-packet
```

The output path must not exist. Repeated attempts use new directories; previous
packets and failed execution logs stay intact. Source and artifact archives,
the proxy tree, documentation and provenance have SHA-256 checksums. This is
local immutability by refusal to overwrite and digest validation; retention or
object locking on an owned endpoint remains an infrastructure prerequisite.

## Prerequisites and provenance

Preserve the `dl-core` prerequisite: provision a trusted Go toolchain first and
pass its executable explicitly via `--core`. Automatic toolchain download is
disabled. Its version, executable digest and Go environment are captured.
Preserve the `dl-deps` prerequisite: provision the dependency proxy before this
adapter runs and pass its root via `--deps`. For this module it must contain
`golang.org/x/sys/@v/v0.28.0.{info,mod,zip}`. A Go download-cache tree can serve as
a local rehearsal input. These are adapters to pre-provisioned inputs, not
implementations or qualification of the upstream `dl-core`/`dl-deps` services.
The dependency hashes, original `go.sum`, `go mod verify` output and full module
graph are retained. The checksum database is disabled only for the offline
staging rehearsal; `go.sum` still authenticates x/sys. An owned service must
provide its own trust, retention, access and dependency provenance policy.

Every Go subprocess uses `GOTOOLCHAIN=local`, `GOWORK=off`, `GOPRIVATE=` and
`GONOPROXY=none`. Its only proxy is a local `file://` URL, without a comma,
pipe or `direct` fallback. Builds use fresh module and build caches. The
vanity module path appears in proxy paths and import strings;
it does not authorize a source-host network request. No binaries are run except
Go tooling; the external consumer is compiled and installed, never served.

## External consumer installation

`scripts/release/consumer/main.go` is copied to a separate module outside the
source tree. The packet records the exact generated `go.mod`, pseudo-version,
proxy, empty cache directories, `go mod tidy`, dependency verification, module
graph, `go build`, `go install` and `go version -m` output. There is no replace
directive, vendor tree, source-host fallback or inherited Go workspace.
To repeat manually with new empty directories and the packet's version:

```sh
export GOPROXY=file:///absolute/path/to/new-packet/proxy
export GOSUMDB=off GOTOOLCHAIN=local GOWORK=off GOENV=off
export GOPRIVATE= GONOPROXY=none GONOSUMDB=none GOFLAGS=-p=2
export GOMODCACHE=/absolute/path/to/new-empty-module-cache
export GOCACHE=/absolute/path/to/new-empty-build-cache
export GOPATH=/absolute/path/to/new-empty-gopath
# In a separate module, require ublk.ehrlich.dev/go-ublk at packet.version.
nice -n 10 go mod tidy
nice -n 10 go mod verify
nice -n 10 go build ./...
nice -n 10 go install ./...
```

A file proxy rehearsal is not owned endpoint qualification. There is no owned
URL or service credential configured in this repository. Endpoint TLS,
authentication, routing, access from a separate host, retention and operation
without public fallbacks remain blocked until infrastructure is provided.

## Qualification and support

The original `make release-check` is run unabridged, including five 60-second
fuzz targets, unit and race tests and suite compilation. `SUITE_OUT` changes
only the compilation destination, keeping generated evidence out of source.
`GOFLAGS=-p=2` caps Go package concurrency. Full output retains test skips and
exceptions. A passing device-free check is only one release prerequisite.

The support requirement remains the complete scope in
`site/content/go-ublk/releases.md`: mainline 6.0 through 7.3-rc plus every
major-distribution kernel in `test/matrix/distros.tsv`, all tests on kernels
with ublk except documented kernel defects, and systemd crash/upgrade recovery
with verified I/O. Six dispatch kernels cannot substitute for that scope.
The packet copies the complete historical matrix, runs detail, kernel fetch
manifest and known-bug notes. Its support table lists every historical row,
including no-ublk, failure and skip details, with its original SHA and marks
final-candidate qualification pending. Historical results are not reruns.

Current candidate kernel execution and systemd lifecycle evidence must be
provided separately in disposable test guests. Accepted lifecycle and benchmark
packets are not present among this checkout's inputs. The packet binds hashes
of available historical lifecycle and performance notes, explicitly marking
current acceptance blocked. Old performance figures are not candidate claims;
no new throughput claim is made. `qualify` exits nonzero while these blockers
remain. Device-free work never opens a ublk control device or boots a guest.

## API migration and candidate changelog

Relative to b04d520 this candidate adds private distribution tooling and an
external compile-only consumer. It changes no exported API or runtime behavior.
From v0.2.0 the source also includes the offline compressed RAM and snapshot
examples and source-host link updates. The v0.2.0 migration notes in the copied
release changelog remain authoritative: concurrent backends within a queue,
graceful serving-context cancellation, `ErrStopped` on restart, silent default
logging, errno propagation and explicit feature failures. Audit backend
concurrency, stop error handling and recovery before upgrading older consumers.

## Rollback and publication handoff

Retain the last accepted packet, its SHA, checksums, module version and matching
backend/data format before any private rollout. If qualification fails, keep
that version pinned; do not replace its proxy objects. To roll back a consumer,
restore the previous exact require version and trusted proxy/artifact digests,
then rebuild and compile in fresh caches. For a running service, use the
existing deployment/recovery procedure only after confirming backend format
compatibility; otherwise drain and unmount before changing binaries. A stopped
device cannot restart. Do not delete live devices or assume reversing a binary
reverses data changes. Re-run the full release criteria after any source change.

The output is a blocked private candidate packet until all qualification inputs
exist for its SHA. Bryan separately authorizes tags, uploads, releases,
deployment and announcements. The adapter performs none of those operations.
