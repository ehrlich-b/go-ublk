---
title: "One request, end to end"
weight: 10
---

## What you are building

Suppose your program already maps byte offsets into compressed chunks. You want
an ordinary Linux filesystem to store files on it. ublk lets that program serve
a block device. The filesystem still decides how directory entries, allocation
maps and journal records become reads and writes. Your backend sees offsets,
lengths and operation flags. It does not receive filenames or an instruction to
create a directory. A regular backing file is one possible storage implementation;
it is not a filesystem implementation.

A block device exposes a capacity and logical block geometry. A filesystem puts
meaning on those blocks. You can exercise raw blocks without formatting anything.
Formatting writes filesystem metadata; mounting introduces filesystem caching and
ordering behavior. Start by verifying byte reads and writes, then add a filesystem
only in a disposable environment with an independently verified device identity.
For this lesson, all runnable work uses regular scratch files or RAM.

The kernel can merge, split and schedule work between an application and the
driver. An application write is therefore not necessarily one backend request.
Linux's [blk-mq introduction and operation](https://docs.kernel.org/6.12/block/blk-mq.html)
explains software staging queues, hardware dispatch queues and tags. Here a
“hardware queue” is a kernel queue abstraction even though our storage is software.

**Checkpoint 1.** Does a backend need to parse ext4 to serve an ext4 filesystem?

**Answer.** No. It must preserve the block interface contract. The kernel's ext4
code owns filesystem layout. A storage format such as a compressed chunk map is
the backend's separate concern; exporting it as blocks does not make it ext4.

## Two planes and three device names

The control plane creates and configures a device, starts it, stops it and deletes
it. The data plane repeatedly receives and completes block requests. Keep them
separate: a backend cannot finish draining requests if its queue thread is stuck
waiting for a control command that needs those requests to finish.

| Name | Purpose | Typical owner |
|---|---|---|
| `/dev/ublk-control` | Management commands | Library controller |
| `/dev/ublkcN` | Per-device queue descriptors and data commands | Server's queue engine |
| `/dev/ublkbN` | Ordinary block I/O | Application or filesystem |

The [kernel's ublk design](https://docs.kernel.org/6.12/block/ublk.html#design)
describes ADD_DEV, SET_PARAMS, START_DEV, STOP_DEV and DEL_DEV, plus the fetch and
commit protocol. Creating the character device does not yet make a serving block
device. Queue resources must be ready before START_DEV. Shutdown must preserve
serving capacity while the kernel drains requests, then release queue resources
and finally the registration. go-ublk's [lifecycle](/go-ublk/lifecycle/) implements
that order; the [source contracts](/go-ublk/contracts/) describe caller duties.

**Checkpoint 2.** ADD_DEV succeeded. Can you assume clients can read blocks now?

**Answer.** No. Parameters, queue setup and START_DEV still have to succeed. A
failed create/start path also needs to unwind the resources already acquired.

## io_uring is the transport, not your storage policy

io_uring gives a process submission and completion rings. An SQE describes an
operation to submit; a CQE reports its completion and a result. The rings do not
make a write durable and do not implement compression, replication or error
policy. In ublk the server posts URING_CMD operations on the character device.
A fetch command waits until the kernel has work for its queue/tag. Its completion
means the descriptor is available to handle, not that the client's read or write
has completed.

In copy mode, a write's bytes are available to the server before backend handling;
for a read, the server fills its buffer before committing. The authoritative
layout and operation flags are in the
[Linux v6.12 UAPI header](https://github.com/torvalds/linux/blob/v6.12/include/uapi/linux/ublk_cmd.h).
See [data plane](/guide/data-plane/) for descriptor indexing and
[data copy](/guide/data-copy/) for modes. Later zero-copy features change buffer
handling and must be negotiated; they do not relax completion or durability duties.

The server can use entirely different I/O machinery behind this transport.
go-ublk's ordinary Backend methods are synchronous Go calls dispatched concurrently;
a Handler can arrange asynchronous work and complete a request later. Neither
choice makes it safe to retain a buffer after its ownership expires.

## Queue and tag ownership

A tag is unique within a queue while its request is outstanding. The identity is
**(queue ID, tag)**; tag 3 on queue 0 is different from tag 3 on queue 1. Tags are
reused, so they are not permanent transaction IDs. A completion for an old use
must never be applied to a new request in the same slot.

For the non-batch protocol, think of a slot as a sequence of ownership transfers:

1. Server posts FETCH_REQ for the slot; it waits for the kernel.
2. A successful fetch CQE gives the server a descriptor and, in the ordinary
   copy mode, access to the request data buffer.
3. The backend or Handler owns the work until it finishes. Each live request
   needs exactly one completion, including failures.
4. COMMIT_AND_FETCH_REQ reports the result and re-arms the same slot. The server
   must stop using the old descriptor and data when it gives them back.
5. The next delivered request can reuse the slot and its buffer.

This ownership model is an explanation of the
[v6.12 driver](https://github.com/torvalds/linux/blob/v6.12/drivers/block/ublk_drv.c),
not a promise that every later mode uses identical commands. go-ublk's
[Request contract](https://gitlab.com/ehrlich-b/go-ublk/-/blob/b04d520a3f0fb6e4ddd825d52d78776f594a43a1/request.go)
ends the caller's access at Complete, which may precede transport submission.
A Backend has an even shorter borrowed-buffer lifetime: just its method call.

Queues and tags allow work to overlap. They do not establish a total order of
writes across queues. If a compressed chunk requires read/modify/write, protect
the entire chunk operation, including updates from other queues. Calling Seek
then Read on one shared file offset is also unsafe; use positional I/O.

**Checkpoint 3.** You saved `r.Data`, called Complete, and queued a background
checksum using the saved slice. Is that safe?

**Answer.** No. Completion releases the data. Compute before completion or copy
the required bytes into memory you own. A late write through the slice could
corrupt a different request after the tag is reused.

## A request trace you can explain

This is a **worked protocol trace**, not a captured guest transcript. Assume a
512-byte sector unit, a volatile file-backed cache, ordinary copy mode, one
queue, and a backend that implements Flush as file Sync. A 4 KiB write at byte
8192 has sector 16 and length 8 sectors. Filesystem splitting and merging are
omitted so we can follow one request.

| Step | Event | What may be concluded |
|---|---|---|
| 1 | Queue 0 posts FETCH_REQ for tag 3 | Slot is armed; no client I/O is complete |
| 2 | Kernel assigns WRITE, sector 16, 8 sectors | Backend range is bytes [8192, 12288) |
| 3 | Fetch CQE arrives; server calls WriteAt(data, 8192) | Data is borrowed until WriteAt returns |
| 4 | WriteAt returns 4096, nil; server commits tag 3 | This write succeeded; with a volatile cache it may still be cached |
| 5 | A subsequent FLUSH reaches a tag; backend calls Sync | Success must wait for the backend's persistence boundary |
| 6 | FLUSH commits successfully | Relevant earlier completed writes meet that durability contract |
| 7 | READ of the same range is delivered and committed | Returned bytes must match the written pattern |
| 8 | STOP drains, queues join, DEL releases registration | Caller can now close the backing file |

Use [the file-backed example's tests](/learn/walkthrough/#file-contract) to verify
the byte and Sync portions without a kernel device. That evidence does not prove
steps involving kernel commands, crash recovery, or power-loss persistence.

**Checkpoint 4.** Can a fetch CQE be logged as “write completed to application”?

**Answer.** No. It only hands the request to the server. Application completion
follows backend handling and result commitment through the driver.

## Read, write, flush and FUA are different promises

A successful read returns the requested bytes. A short backend read with no
error is not silent success; go-ublk's adapter converts it to an error. A
successful ordinary write accepts the requested bytes according to the device's
advertised cache policy. A short write must not be acknowledged as a full write.
The go-ublk [adapter source](https://gitlab.com/ehrlich-b/go-ublk/-/blob/b04d520a3f0fb6e4ddd825d52d78776f594a43a1/internal/queue/adapter.go)
normalizes these results before completion.

With a volatile write cache, completion can precede persistence. Flush establishes
the promised persistence boundary for relevant prior writes. FUA requires the
flagged write's own data to reach stable storage before completion; it is not a
request to persist every unrelated cached write. A preflush orders persistence of
prior writes before the associated payload. The block layer can arrange a flush
sequence when a device cannot honor native FUA.

These distinctions come from the kernel's
[writeback cache contract](https://docs.kernel.org/block/writeback_cache_control.html).
An fsync at the application layer passes through filesystem and block-layer logic;
do not expect every fsync to appear as one identically named backend operation.

For go-ublk, VolatileCache must describe the backend truthfully. EnableFUA is
honored for a suitable FUABackend or Handler; a plain Backend leaves FUA to the
block layer's emulation. The buffered loop example uses file Sync for Flush;
its synchronous mode opens with O_DSYNC. RAM examples offer no survival across
process exit or power failure. A successful RAM Flush is not a persistence test.

**Checkpoint 5.** May a buffered file backend advertise no volatile cache to
avoid implementing Flush?

**Answer.** No. That would allow the block layer to omit persistence operations
that the backend still needs. Implement a truthful flush boundary or make writes
meet the advertised write-through contract before acknowledging them.

## Negotiate before using a feature

A header tells you what a program can name. It does not prove that the running
kernel implements it. Read capabilities, request needed features, inspect what
ADD_DEV accepted, and validate returned geometry and parameter types. Do not
continue with silently weakened durability or unsupported buffer modes. Older
kernels may lack the feature-query command; compatibility code needs an explicit
baseline rather than interpreting every query failure as “supports everything.”

This lesson's v6.12 header includes GET_FEATURES and ioctl-encoded commands.
go-ublk's source baseline always uses encoded commands and therefore requires
Linux 6.4 or newer; optional functionality requires its own probes and tests.
Read [kernel compatibility](/go-ublk/source-compatibility/) and the
[feature guide](/guide/features/) before selecting flags. Distribution backports
make a version string insufficient evidence of support.

**Checkpoint 6.** A new header defines a zero-copy flag. Is compiling with it
sufficient to enable the feature?

**Answer.** No. The running kernel, negotiated mode, library path and backend
must all support it. A reserved or rejected bit is not a working capability.

Continue with [the walkthrough](/learn/walkthrough/), then the
[go-ublk pitch](/go-ublk/pitch/) or [lib-ublk source status](/lib-ublk/).
