# Advanced-mode guest experiment

This payload answers whether the selected data path ran and how its reads
compare with copy mode on the same guest. It exports a tmpfs file through a
small test server using copy, user-copy, batch, automatic file zero-copy,
batch plus automatic file zero-copy, and shared-memory modes. Linux 6.16
runs the copy control and automatic file zero-copy; the selected newest 7.x
matrix kernel runs all six. The public library negotiates automatic
registration whenever the kernel offers it, so there is no manual-only arm.

Build just the two required binaries and boot an extracted matrix kernel:

```sh
MATRIX_HOME=/absolute/scratch nice -n 10 bash test/matrix/build-modes.sh
nice -n 10 python3 test/matrix/run-modes.py \
  --matrix-home /absolute/scratch --kernel mainline-7.3.1 \
  --qemu /path/to/qemu-wrapper --out /absolute/captures/7.3.1
nice -n 10 python3 test/matrix/run-modes.py \
  --matrix-home /absolute/scratch --kernel mainline-6.16.12 \
  --qemu /path/to/qemu-wrapper --out /absolute/captures/6.16.12
nice -n 10 python3 test/matrix/modes/report.py \
  --run /absolute/captures/7.3.1/results.log \
  --run /absolute/captures/6.16.12/results.log \
  --out /absolute/captures/summary.json
```

The standard matrix userland and kernel extraction tools supply userland.cpio,
vmlinuz, modules.cpio, kinfo.json and fetch.json. KVM access and an unprivileged
host process are required. The runner refuses the exact hostname `forge` and
host root. QEMU has no network, host block devices or shared host filesystem.
Only the guest's `/init` loads ublk_drv. The Go binary additionally requires
guest root, hostname `matrix` and the `goublk.modes=1` boot marker. `--proof-only`
runs the small path-verification fragment without collecting timings.

Each mode first passes fio CRC32C write and readback of 256 MiB. Kernel function
profiling proves that the copy control reaches ublk_copy_user_pages. File
zero-copy must instead reach io_read_fixed and io_write_fixed, with no kernel
copy calls or backend ReadAt/WriteAt calls. An instrumented manual-registration
helper must have zero calls. When 6.16 inlines that helper, the report instead
requires exactly one ublk command per data request, excluding the extra commands
that manual registration and unregistration would require.
The kernel must read back the requested feature bits. Shared memory uses fio's
mmapshared buffer allocator over a file mapped and registered by the server;
FlagSharedMemory and an alias into that region are counted for every request.
The kernel profile must show no transfer copies and the handler no fallback.
Shared memory still performs a file-backend read/write; it eliminates only the
kernel/server transfer copy. Kernel profiling is off for timed samples.

Both arms have queue merging disabled: the shared-memory matcher requires
contiguous offsets across the whole request, and adjacent disk requests need
not occupy adjacent fio buffer slots. A diagnostic with default merging is
useful for observing legitimate copy fallback, but does not establish a pure
shared-memory path. The report rejects fallback in timed shared-memory samples.

Each workload uses two ABBA blocks against a separate copy device. Copy versus
copy provides the A/A floor. The report checks order, sample completeness,
workload options, verification sizes, kernel warnings, path counters and raw
feature readback before computing ratios. It accepts plain or gzipped serial
captures and never opens a device. `report_test.py` checks the paired math and
rejection of incomplete/reordered samples. The observations and limits live in
[evidence/modes.md](../../../evidence/modes.md); they are not general throughput
claims. Launch and exit metadata record the input/source hashes and command;
retain these and compressed console, serial and QEMU logs with the report.
