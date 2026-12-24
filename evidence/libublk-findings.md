# lib-ublk findings from running go-ublk on its conformance test

For the lib-ublk track. lib-ublk was read at `59a9ac8359b591595f602a60a440f0f53bd20b4c` and not changed.

**No fault was found in lib-ublk's data path.** Its engine and go-ublk's were given the same 31,104 I/O
descriptors (`TestDescriptorDecisionsMatchLibUblk`); wherever they differ the kernel cannot produce the
descriptor, and on read-only devices lib-ublk was the one that was right. Every wire struct, command number
and flag value the two share is equal (`TestABIMatchesLibUblk`).

What follows are limits of its test harness, which make a device-free pass say less than it might, and
two small points. Each case is run by `evidence/libublk-cases.sh <lib-ublk checkout>`; its output here is
in `libublk-cases.out`. Driver lines are `drivers/block/ublk_drv.c` at the tags `docs/KERNEL-MODEL.md` names.

## 1. The fake answers 0 to control commands it does not implement (test gap, medium)

`src/fake.zig`'s `deliverControl` ends its command switch in `else => {}` and returns success.

- Case `1`: `GET_QUEUE_AFFINITY` (`0x80207501`) returns 0 and leaves the mask unwritten (`aaaaaaaaaaaaaaaa`),
  and so does command `0xee`, which no driver has.
- Driver: an unknown command is refused: `ret = -ENOTSUPP;` (v6.12:2968), `ret = -EOPNOTSUPP;`
  (v6.19.14:3869, v7.4:6046). `GET_QUEUE_AFFINITY` is real and fills the buffer.
- Consequence: a binding that sends a wrong or misencoded control command passes. go-ublk sends
  `GET_QUEUE_AFFINITY`, and `test/conformance/run.py` prints that the fake did not implement it.

## 2. The fake does not enforce the order or identity the driver does (test gap, medium)

- Case `2a`: `COMMIT_AND_FETCH` as a tag's first command is accepted. Driver: a tag the server does not
  own cannot be committed: `if (!(io->flags & UBLK_IO_FLAG_OWNED_BY_SRV))` (v6.12:1766,
  v6.19.14:2441, v7.4:3537).
- Case `2b`: `START_DEV` succeeds with a pid that is not the sender's and with no tag fetched. Driver:
  START waits for every FETCH (`wait_for_completion_interruptible(&ub->completion)`, v6.12:2244,
  v6.19.14:2962) and v6.19.14 and v7.4 refuse a foreign pid: `if (!ublk_validate_user_pid(ub, ublksrv_pid))`
  (v6.19.14:2965, v7.4:4675). v6.12 only asks that it be positive (v6.12:2208).
- Consequence: a device-free pass cannot show that a server fetches first, fetches every tag before START,
  or sends its real pid. go-ublk's own kernel model (`internal/kmodel`) enforces all three.

## 3. `ADD_DEV` leaves `ublksrv_pid` 0 (cosmetic)

Case `3`: after the engine's `ADD_DEV` the pid the driver holds is 0; go-ublk sends -1, which is what the
driver itself puts there when it resets a device (`ub->dev_info.ublksrv_pid = -1;`, v6.12:1611,
v6.19.14:2024, v7.4:3035). On v6.12 `GET_DEV_INFO` before START therefore reports pid 0; v6.19.14 and v7.4
report -1 whatever was sent (v6.19.14:3341, v7.4:5145). No server is harmed by it.

## 4. The shared numbers have one origin (note)

The brief for this comparison expected `src/ublk.h` to hold the wire layouts. It holds only the library's
own ABI; the wire structs and command numbers are in `src/uapi.zig`, whose header comment says they came
from go-ublk's fixtures. So the two agreeing does not show either is right. go-ublk's side is checked
against the kernel header by `TestKernelCFixtures`; lib-ublk's own layout tests compare with literals written
into `uapi.zig`, not with the header.
