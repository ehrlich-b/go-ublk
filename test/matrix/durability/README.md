# Disposable guest reset witness

This opt-in matrix payload runs `test/crash` and the bounded witness replay
against `examples/ublk-loop` on an ext4 QEMU virtio disk. The controller runs
unprivileged, refuses host root and the exact hostname `forge`, and never opens
a host block device. Module loading, mkfs, mounts and ublk devices happen only
inside its throwaway guest. Use locally unpacked QEMU packages or the existing
matrix toolbox; no host installation is needed.

Prepare the matrix kernels with `fetch.py` and `extract.sh` as documented in
the parent README. Extraction includes virtio block/PCI modules and their
dependencies. The guest needs Python in addition to the usual matrix userland:

```sh
MATRIX_EXTRA_PKGS=python3 MATRIX_HOME=/scratch/matrix bash test/matrix/build-userland.sh
```

Commit the checkout first. The runner records its clean commit, Go build
metadata, binary hashes, kernel/package manifests, QEMU commands, host UID and
all serial receipts. It builds only the two small programs it needs. Run from
the repository root with fresh output/work directories outside the checkout:

```sh
nice -n 10 python3 test/matrix/durability/run.py \
  --matrix-home /scratch/matrix --qemu /scratch/tools/qemu \
  --work /scratch/reset-work --out /scratch/reset-evidence \
  --kernel mainline-6.12.115 --kernel mainline-7.4-rc1 --cycles 10
```

Guests default to 4096 MiB (`--mem`, minimum 2048). A preliminary run at
768 MiB intermittently left only about 22 MiB available after early kernel
reservations on 7.4-rc1, causing initramfs unpacking to fail before the payload
could run. Those are boot failures and must be retained as failed attempts;
they cannot count as completed durability comparisons.

Each kernel/mode pair has ten independent cycles. Every cycle formats a fresh
64 MiB disk inside the guest and persists the initial zero images before the
tested writes. A 32 KiB `test/crash` torrent runs concurrently with sixteen
512-byte generations written through a second ublk-loop device. Each generation
uses a separate offset so later writes cannot hide a lost generation. The
writer uses O_DIRECT to bypass the guest's block page cache. Under `-sync` it
receipts the completed write without a subsequent flush. Under buffered mode
it receipts a completed block-device fsync checkpoint. The controller fsyncs
each external receipt before acknowledging it over serial. It kills QEMU with
SIGKILL once at least two stress generations have also been flushed, while
the torrent remains active; there is no graceful daemon or guest shutdown.

Recovery boots the same disk, checks its hash across the stopped interval,
mounts ext4 normally (including journal recovery), then runs both `crash check`
and `test/durability/witness_replay.py` inside the guest. Lost-write and torn-write
controls damage copies in guest tmpfs, recompute observation digests and must
fail both oracles. A failed cycle is recorded with its kernel, mode and bug ID;
the runner returns nonzero. Compressed serial/console/QEMU logs and actual
recovered bytes are retained with checksums. Deadlines kill and reap QEMU even
if the guest stops responding. No throughput claim is made.

The replay schema stays synthetic and unqualified: its packet is an explicit
projection of the externally receipted live operations and recovered bytes.
The schema's `FUA` represents its abstract persistence boundary for an O_DSYNC
completion; it does not assert native FUA advertising. The packet itself makes
no live claim. The separate controller evidence establishes the guest reset
experiment. **A guest reset is not host power-loss proof**; physical host caches
remain intact. Daemon-only crash recovery, native FUA, physical power loss,
cross-queue ordering and long soaks are outside this experiment.

Recheck retained evidence without booting a guest, using ordinary files only:

```sh
nice -n 10 python3 test/matrix/durability/audit.py \
  --evidence /scratch/reset-evidence --scratch /scratch/recheck
```

This verifies the current commit, all four matrix cells, receipt history,
transport, write-cache mode and binary/kernel identities, then reruns the
positive replay and both injected controls against the retained bytes and
both oracles. It rejects missing cells, receipts, artifacts or controls.
The original `test/durability/test_witness_replay.py` contract remains intact.
The small host-controller regression uses a fake QEMU process and no devices:

```sh
nice -n 10 python3 -B -m unittest discover -s test/matrix/durability -p 'test_*.py' -v
```
