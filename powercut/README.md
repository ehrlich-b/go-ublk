# Exploring power cuts

Run these commands from the module root on 64-bit Linux. The core package is
pure Go. The ext4 experiments need cc, an executable temporary directory,
procfs and dynamically linked mke2fs, debugfs and e2fsck (tested with 1.47.2).
They use regular files as an ordinary user. No device or mount is needed.

```sh
CGO_ENABLED=0 go test -p 2 ./powercut/...
CGO_ENABLED=0 go run ./powercut/cmd/powercut small
CGO_ENABLED=0 go run ./powercut/cmd/powercut scale
CGO_ENABLED=0 go run ./powercut/cmd/powercut toy
```

* `small` generates ten different transactions with and without a flush.
  Both cuts of each ordered stream and the single cut of each unordered
  stream are checked. Each line pairs lazy runs with the full image count.
  The command verifies that every mask belongs to exactly one leaf and has
  the same recovery result. A mismatch fails the command and saves its
  pre-repair image in the system temporary directory. Pass
  `-witness-dir DIR` before the experiment name to select another directory.
* `scale` journals 50, 100 and 200 changed blocks, plus journal bookkeeping.
  It prints leaves before the barrier and after issuing the commit, then
  sums the runs for those two crash points. The pre-flush cut includes the
  filesystem superblock and has no commit. Recovery can read successive
  journal descriptors even when the commit is absent.
* `toy` creates /new/file with 2,500 Z bytes. It fixes the earlier writes as
  landed with FUA and leaves the final nine writes uncertain, including the
  commit. It prints each distinct exit-0 tree that differs from both source
  trees, with a witness mask and file digest. The lowest bit selects the
  first uncertain write.

## Model

A `powercut.Stream` is an ordered JSON array, with byte offsets and base64
data. For example, this writes AB at offset 0, persists C at offset 2 and
then flushes the earlier write.

```json
[
  {"op":"write","offset":0,"data":"QUI="},
  {"op":"marker","text":"data accepted"},
  {"op":"fua-write","offset":2,"data":"Qw=="},
  {"op":"flush"}
]
```

`powercut.Split(base, stream)` returns a cut just before each completed
flush and one at the end. To examine another cut, pass a prefix of the
stream. Each ordinary write in an epoch has its own independent loss bit.
Split multi-block requests into records to model independent block loss.
Landed writes apply in issue order, so a surviving later version hides
earlier versions where their byte ranges overlap. A marker is descriptive.
FUA guarantees its own bytes without flushing unrelated writes.

`powercut.Explore` takes a deterministic recovery callback on an `*Image`.
Read with `ReadAt` and apply repairs with `WriteAt`. Each run starts with a
fresh overlay. On the first visible read of an uncertain write the default
is lost. The next run repeats the path up to its last lost choice, flips
that choice and discovers a new suffix. Each unobserved bit can vary freely
because its value influenced neither the recovery nor its observations.
This saves runs only when those reads leave some bits undecided. The worst
case is still exponential. `powercut.BruteForce` constructs every image in
issue order, up to 12 bits, and passes each to a separate callback.

## ext4 observations

`ext4.Lab.Generate` uses `mke2fs -d`, applies trusted debugfs commands and
journals the changed blocks with `jo`, `jw -b` and `jc`. A second diff and
the logical block order of inode 8 give the stream. `Transaction.Stream(true)`
inserts the flush immediately before the JBD2 commit. The unflushed variant
models a broken ordering guarantee. These synthetic journals have no
per-block checksums.

`Lab.Lazy` starts `e2fsck -fy` and the debugfs observers on the same image.
An independently compiled preload shim matches the scratch inode across
reopens. Each process has a private Unix socket to the Go overlay. Sync
acknowledges repair writes, which are visible for the rest of that run.
The oracle, `Lab.Plain`, uses a complete memory-backed regular file with
ordinary I/O. The shim assumes serial libc I/O and rejects a run that makes
no socket reads. Direct system calls and memory mappings would require a
different interceptor.

The outcome includes the checker exit code, SHA-256 of recursive directory
listings and named files, and the exact named file bytes. Missing files are
distinct from empty files. Unreadable trees after failed repairs include the
observer diagnostics. On debugfs 1.47.2, `ls -R` prints a usage error.
Walking `ls -p` by inode includes subdirectories. The toy also prints the
exit/file-only grouping for comparison with that constant listing error.
