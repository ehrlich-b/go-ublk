# Block device approaches

This is a feature orientation, not a performance ranking. “Recovery” means
surviving a userspace server restart with the device retained; it does not mean
power-loss durability. Features can depend on kernel version and backend.
“Unknown” means the cited material did not establish the answer.

| Project | Multi-queue | Recovery | Zero-copy | cgo | License |
| --- | --- | --- | --- | --- | --- |
| [go-ublk](https://gitlab.com/ehrlich-b/go-ublk) | Yes | Yes, including reissue | File fixed buffers and shared memory, subject to kernel support | No | MIT |
| [e2b-dev/ublk-go](https://github.com/e2b-dev/ublk-go) | Unknown | Unknown | Unknown | Unknown | Unknown |
| [libublk-rs](https://github.com/ublk-org/libublk-rs) | Yes | Unknown | Yes, registered buffers | Not applicable (Rust) | MIT/Apache-2.0 |
| [ublksrv](https://github.com/ublk-org/ublksrv) | Yes | Yes | Yes, optional | Not applicable (C/C++) | Library LGPL-2.1 or MIT; other code GPL-2.0 or MIT |
| [NBD](https://github.com/NetworkBlockDevice/nbd) | Multiple connections, not ublk queues | Implementation dependent | Implementation dependent | Implementation dependent | Protocol has no single implementation license |

Sources read 2026-10-30: [go-ublk source and license](../README.md),
[libublk-rs README and licenses](https://github.com/ublk-org/libublk-rs),
[ublksrv README and licenses](https://github.com/ublk-org/ublksrv),
[ublksrv feature options](https://android.googlesource.com/platform/external/ublksrv/+/f460ae11aff6ee67b7da69451bb529e0c5a17262/ublksrv_tgt.cpp),
[Linux ublk zero-copy documentation](https://docs.kernel.org/block/ublk.html),
[NBD protocol](https://github.com/NetworkBlockDevice/nbd/blob/master/doc/proto.md)
and [Linux NBD](https://docs.kernel.org/admin-guide/blockdev/nbd.html).
The e2b repository URL returned 404 on that date; its capabilities and license
are left unknown until an accessible primary source can be checked.
