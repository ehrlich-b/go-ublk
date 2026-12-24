# Model of the kernel's side of ublk

`internal/kmodel` is a model, in Go, of what the ublk driver does with a device: its states, every control command go-ublk sends, the per-tag commands, and above all what happens when the server dies. go-ublk's tests run against it, so recovery and cleanup are tested with no device, no module and no root. Only tests import it.

It was written from the driver's source, not from go-ublk's idea of the driver. Every step cites the line that performs it.

## Sources

Two files were read, `include/uapi/linux/ublk_cmd.h` and `drivers/block/ublk_drv.c`, at three tags:

<!-- sources:start -->
| Version | Repository | File | sha256 |
| --- | --- | --- | --- |
| v6.12 | torvalds/linux | ublk_cmd.h | `228b0e1814e0512ea1e139ad222042adcb20ba47d6e8faf8a33c1f75a43960ec` |
| v6.12 | torvalds/linux | ublk_drv.c | `88c03e8fb6969670cd98a8354af367ac7888e38ea829eff37182af8d9300d67c` |
| v6.19.14 | gregkh/linux | ublk_cmd.h | `b33e00cd199499fb8ba2ca8e4edb5ef0c737ef37ce9ff45d2c813cf5aae44b90` |
| v6.19.14 | gregkh/linux | ublk_drv.c | `22af048208d4c733a49df224c2a773d22e7b13a6e4bef2d2b020e9f2bd921987` |
| v7.4 | torvalds/linux | ublk_cmd.h | `8a9b33dbec41f4ff9fd7713def797c83dc34fd343f6c336e4a61115d3c053071` |
| v7.4 | torvalds/linux | ublk_drv.c | `e1bd2f6f7cf1ebe785fe8b6fabf23f5639e78fefbaa746302f5c195e2baa776b` |
<!-- sources:end -->

v6.19.14 is the newest 6.x release, and it has the "live, no owner" window. v7.4 is there for `TRY_STOP_DEV`, `REG_BUF` and `UNREG_BUF`, which go-ublk sends and no 6.x driver has.

A citation such as `ub->ub_disk = NULL;` (v6.12:1612, v6.19.14:2025, v7.4:3036) means that line of `ublk_drv.c` in each version, and that the line contains the quoted text. `TestSourceCitations` checks every citation on this page and in the model against `internal/kmodel/testdata/ublk_drv-lines.txt`, which holds the cited lines. Given the source, it also checks the checksums and that file:

```bash
K=/tmp/ublk-src
for t in torvalds/v6.12 gregkh/v6.19.14 torvalds/v7.4; do
  u=https://raw.githubusercontent.com/${t%/*}/linux/${t#*/}
  curl -fsS --create-dirs -o $K/${t#*/}/ublk_cmd.h $u/include/uapi/linux/ublk_cmd.h
  curl -fsS --create-dirs -o $K/${t#*/}/ublk_drv.c $u/drivers/block/ublk_drv.c
done
GOUBLK_KMODEL_SRC=$K go test -count=1 -run TestSourceCitations ./internal/kmodel
```

After changing a citation, run it with `GOUBLK_KMODEL_WRITE_DOC=1` as well, which rewrites the file.

## Running the tests on the model

```bash
GOUBLK_KMODEL=1 go test -p 2 -count=1 ./...
GOUBLK_KMODEL=1 GOUBLK_KMODEL_DROP=recovery go test -count=1 ./... -run 'TestKillLeavesNoDevice|TestRecover'
```

With `GOUBLK_KMODEL=1`:

- The control-plane tests (`internal/ctrl`) get their answers from the model instead of a hand-written fake.
- The queue tests (`internal/queue`) have every per-tag command checked by the model's rules as well as by their own fake.
- The device-creation and cleanup tests of the root package run on the model, and a scripted error that no driver version returns for that command fails the test.

The whole-device tests in `kmodel_lifecycle_test.go` always run on the model.

`GOUBLK_KMODEL_DROP` removes one transition, by its name in the table below. A test that needed it then fails and names it with its source line. `TestModelCanFail` drops each transition in turn, in each version, and requires some scenario to notice.

## Device states

`GET_DEV_INFO` reports `dev_info.state`. The values are in `ublk_cmd.h` (v6.19.14 lines 315-318).

| State | Meaning | Disk `/dev/ublkbN` | I/O |
| --- | --- | --- | --- |
| `DEAD` (0) | added and never started, or stopped | none | none |
| `LIVE` (1) | started; says nothing about the server being alive | present | goes to the server, or is requeued or failed once `canceling` is set |
| `QUIESCED` (2) | server gone, `USER_RECOVERY` | present | held until recovery |
| `FAIL_IO` (3), not in v6.12 | server gone, `USER_RECOVERY_FAIL_IO` | present | fails at once |

Other state decides what commands do, and is not reported:

- `UB_STATE_OPEN`: `/dev/ublkcN` is open, or its exit work has not finished. One server at a time: `test_and_set_bit(UB_STATE_OPEN, &ub->state)` (v6.12:1306, v6.19.14:1546, v7.4:2421).
- `UB_STATE_USED`: the disk was added and has not been released: `clear_bit(UB_STATE_USED, &ub->state);` (v6.12:697, v6.19.14:866, v7.4:1343) runs on the disk's last close.
- `UB_STATE_DELETED`: `DEL_DEV` ran: `test_bit(UB_STATE_DELETED, &ub->state)` (v6.12:2522, v6.19.14:3285), `test_and_set_bit(UB_STATE_DELETED, &ub->state)` (v7.4:5059).
- `canceling`, `force_abort` and `fail_io`: what a new request meets: `if (unlikely(ubq->canceling)) {` (v6.12:1274, v6.19.14:1448, v7.4:2216).
- The reference count. The number is free when the last reference goes, which can be long after the device was unlinked.

## Control commands

Every control command go-ublk sends, with its `case` in the driver's dispatch switch and the errors its handler returns itself. Any of them can also return `EFAULT`, `EINVAL`, `EPERM` or `EACCES` from copying the arguments or checking permission, and `ENODEV` for an unknown device. A driver that does not know a command returns `EOPNOTSUPP`, or `ENOTSUPP` (524) in v6.12: `ret = -ENOTSUPP;` (v6.12:2968).

<!-- commands:start -->
| Command | Nr | What it does | Errors of its own | v6.12 ublk_drv.c line | v6.19.14 line | v7.4 line |
| --- | --- | --- | --- | --- | --- | --- |
| `GET_FEATURES` | 0x13 | UBLK_F_ALL of the driver | EINVAL | 2916 | 3811 | 5978 |
| `ADD_DEV` | 0x04 | allocate a device | EINVAL, EPERM, EACCES, EINTR, EEXIST, ENOMEM | 2943 | 3838 | 6006 |
| `SET_PARAMS` | 0x08 | store the disk's parameters | EINVAL, EACCES | 2958 | 3853 | 6021 |
| `GET_PARAMS` | 0x09 | read them back, with device numbers | EINVAL | 2955 | 3850 | 6018 |
| `GET_DEV_INFO` | 0x02 | state, pid, geometry, flags | EINVAL | 2939 | 3834 | 6002 |
| `GET_DEV_INFO2` | 0x12 | the same, with a path to check permission on | EINVAL, EPERM | 2940 | 3835 | 6003 |
| `GET_QUEUE_AFFINITY` | 0x01 | CPUs of one queue | EINVAL | 2952 | 3847 | 6015 |
| `START_DEV` | 0x06 | wait for every FETCH_REQ, then add the disk | EINVAL, EINTR, EEXIST, EBUSY | 2933 | 3828 | 5995 |
| `STOP_DEV` | 0x07 | remove the disk; waits for every request | none | 2936 | 3831 | 5998 |
| `TRY_STOP_DEV` | 0x17 | STOP_DEV unless the disk is open | ENODEV, EBUSY | none | none | 6036 |
| `DEL_DEV` | 0x05 | stop, unregister, wait for the number to be free | EINTR | 2946 | 3841 | 6009 |
| `DEL_DEV_ASYNC` | 0x14 | the same without the wait | EINTR | 2949 | 3844 | 6012 |
| `START_USER_RECOVERY` | 0x10 | accept a new server | EINVAL, EBUSY | 2961 | 3856 | 6024 |
| `END_USER_RECOVERY` | 0x11 | wait for every FETCH_REQ, then go live | EINVAL, EINTR, EBUSY | 2964 | 3859 | 6027 |
| `UPDATE_SIZE` | 0x15 | change the capacity | ENODEV | none | 3862 | 6030 |
| `QUIESCE_DEV` | 0x16 | stop dispatching to the server | EOPNOTSUPP, ENODEV, EINTR, EBUSY | none | 3865 | 6033 |
| `REG_BUF` | 0x18 | register shared memory | EOPNOTSUPP, EINVAL, EFAULT, ENOMEM | none | none | 6039 |
| `UNREG_BUF` | 0x19 | unregister it | EOPNOTSUPP, EINVAL, ENOENT | none | none | 6042 |
<!-- commands:end -->

## Read-only devices

For `UBLK_ATTR_READ_ONLY` the driver only marks the disk: `set_disk_ro(ub->ub_disk, true);` (v6.12:521, v6.19.14:584, v7.4:915). `ublk_setup_iod` builds the descriptor for whatever request reaches it, without looking at that mark, so refusing a write that got past the block layer is the server's job. go-ublk answers `EROFS`.

An operation the device does not have never reaches the server at all. Without zones, anything but read, write, flush, discard and write-zeroes fails in the driver: `return BLK_STS_IOERR;` (v6.12:967, v6.19.14:1066), and v7.4 refuses it before building a descriptor: `return ublk_queue_is_zoned(ubq) && ublk_validate_req_zoned(req);` (v7.4:1527).

## Transitions

Every step the model performs. "From" and "To" are device states in capitals, or the part of the device's state that changes.

<!-- transitions:start -->
| Name | From | To | Trigger | v6.12 ublk_drv.c line | v6.19.14 line | v7.4 line |
| --- | --- | --- | --- | --- | --- | --- |
| `add` | (none) | DEAD | ADD_DEV | 2430 | 3187 | 4939 |
| `set-params` | DEAD | DEAD, parameters stored | SET_PARAMS | 2659 | 3438 | 5244 |
| `open` | char device closed | UB_STATE_OPEN | open /dev/ublkcN | 1306 | 1546 | 2421 |
| `ready` | waiting for FETCH_REQ | every tag fetched | the last FETCH_REQ | 1634 | 2086 | 3161 |
| `start` | DEAD | LIVE | START_DEV | 2273 | 3002 | 4732 |
| `resize` | disk present | disk present, new capacity | UPDATE_SIZE | none | 3548 | 5368 |
| `stop` | LIVE, QUIESCED, FAIL_IO | DEAD | STOP_DEV, or DEL_DEV | 1610 | 2023 | 3034 |
| `try-stop` | LIVE, QUIESCED, FAIL_IO | DEAD | TRY_STOP_DEV with no opener | none | none | 5122 |
| `delete` | registered | char device unlinked | DEL_DEV, DEL_DEV_ASYNC | 2167 | 2864 | 4534 |
| `free` | last reference dropped | (none) | release of the last reference | 2089 | 2794 | 4458 |
| `reg-buf` | no buffer at the index | buffer registered | REG_BUF | none | none | 5661 |
| `unreg-buf` | buffer registered | no buffer at the index | UNREG_BUF | none | none | 5785 |
| `owner-gone` | ublksrv_pid is the server | ublksrv_pid reads -1, state unchanged | GET_DEV_INFO after the server exited | none | 3346 | 5150 |
| `cancel` | dispatching | canceling | io_uring cancels a command of the closing ring | 1419 | 1865 | 2791 |
| `release` | UB_STATE_OPEN, server gone | exit work queued (v6.12: UB_STATE_OPEN clear) | last close of /dev/ublkcN | 1316 | 1771 | 2671 |
| `timeout` | LIVE, every tag in flight, server gone | canceling | request timeout | 1238 | none | none |
| `exit-stop` | LIVE | DEAD | server gone, no USER_RECOVERY (v6.12 stop_work, later exit work) | 2138 | 1736 | 2629 |
| `exit-quiesce` | LIVE | QUIESCED | server gone, USER_RECOVERY (v6.12 quiesce_work, later exit work) | 1555 | 1740 | 2633 |
| `exit-fail-io` | LIVE | FAIL_IO | server gone, USER_RECOVERY_FAIL_IO | none | 1742 | 2635 |
| `reopen` | UB_STATE_OPEN | char device closed | end of the exit work | none | 1754 | 2648 |
| `quiesce` | LIVE | LIVE, canceling | QUIESCE_DEV | none | 3644 | 5470 |
| `recovery-start` | QUIESCED, FAIL_IO | waiting for FETCH_REQ, state unchanged | START_USER_RECOVERY | 2731 | 3479 | none |
| `recovery` | QUIESCED, FAIL_IO | LIVE | END_USER_RECOVERY | 2769 | 3513 | 5333 |
| `fetch` | tag idle | tag ACTIVE | FETCH_REQ | 1760 | 2295 | 3383 |
| `dispatch` | tag ACTIVE | tag OWNED_BY_SRV | a request arrives | 1076 | 1162 | 1647 |
| `ask-data` | tag ACTIVE | tag OWNED_BY_SRV, NEED_GET_DATA | a write arrives, UBLK_F_NEED_GET_DATA | 1133 | 1315 | 1821 |
| `get-data` | tag NEED_GET_DATA | tag OWNED_BY_SRV | NEED_GET_DATA | 1145 | 2361 | 3456 |
| `commit` | tag OWNED_BY_SRV | tag ACTIVE, request completed | COMMIT_AND_FETCH_REQ | 1787 | 2473 | 3574 |
| `abort-cmd` | tag ACTIVE | tag CANCELED, command returns ABORT | cancel, or STOP_DEV after the disk is gone | 1457 | 1904 | 2844 |
| `requeue-new` | request arrives while canceling | request requeued | USER_RECOVERY without FAIL_IO | 1095 | 1190 | 1675 |
| `reissue` | tag OWNED_BY_SRV, server gone | request requeued | USER_RECOVERY_REISSUE | 1067 | 1819 | 2727 |
| `fail-inflight` | tag OWNED_BY_SRV, server gone | request fails with EIO | no USER_RECOVERY_REISSUE | 1069 | 1821 | 2729 |
<!-- transitions:end -->

## When the server dies

### v6.19.14 and v7.4

1. **The window opens: live, no owner.** `GET_DEV_INFO` looks the pid up each time, starting from `dev_info.ublksrv_pid = -1;` (v6.19.14:3341, v7.4:5145) and filling it in only if `p = pid_task(pid, PIDTYPE_TGID);` (v6.19.14:3346, v7.4:5150) finds a process. The state is copied as it stands. So from the moment the process is gone until step 4, the device reads `LIVE` with pid -1.
2. The dying process's io_uring cancels its commands. The first one sets `ublk_set_canceling(ub, true);` (v6.19.14:1865, v7.4:2791), and from then on new requests are requeued or failed instead of dispatched. Each idle tag's command returns `UBLK_IO_RES_ABORT`. A tag holding a request has no command to cancel, so with every tag in use nothing happens in this step.
3. The last close of `/dev/ublkcN` queues the exit work: `schedule_delayed_work(&ub->exit_work, 0);` (v6.19.14:1771, v7.4:2671). `UB_STATE_OPEN` stays set.
4. The exit work, `static void ublk_ch_release_work_fn(` (v6.19.14:1658, v7.4:2548):
   - sets `canceling` again, for the case where every tag was in use
   - takes back the requests the server held: `USER_RECOVERY_REISSUE` requeues them, every other mode fails them with `EIO`
   - without `USER_RECOVERY`, stops the device, so it becomes `DEAD`; it stays registered
   - with it, sets `QUIESCED`, or `FAIL_IO`. The window closes here.
   - clears `UB_STATE_OPEN` last

The driver never deletes the device. That is the next process's work.

### v6.12

There is no exit work, and the window looks different: `GET_DEV_INFO` copies the stored pid, `copy_to_user(argp, &ub->dev_info, sizeof(ub->dev_info))` (v6.12:2578), so a dead server's pid is still reported.

1. The first cancelled command aborts the queue and schedules `schedule_work(&ub->quiesce_work);` (v6.12:1493) or `schedule_work(&ub->stop_work);` (v6.12:1495).
2. That work sets `QUIESCED`, or stops the device.
3. The last close of `/dev/ublkcN` clears `UB_STATE_OPEN` at once.
4. If every tag was in use there is no command to cancel. Only a request timing out gets the driver to look: `if (!ubq_daemon_is_dying(ubq))` (v6.12:1224), then `if (ublk_abort_requests(ub, ubq)) {` (v6.12:1238). The driver sets no timeout of its own, so this takes the block layer's default of 30 seconds. `Recover` waits a minute for this reason.

v6.12 has a race here that no server can prevent. The cancel of each queue's first command schedules the work, so it can be scheduled a second time while it runs, and `START_USER_RECOVERY` does not wait for it. If that second run is late, it finds the new server in place: `if (ub->dev_info.state != UBLK_S_DEV_LIVE)` (v6.12:1564) lets it quiesce a device that is live again, and its last step, `ublk_cancel_dev(ub);` (v6.12:1569), cancels the new server's commands. `TestV612LateQuiesceWork` shows it on the model. The drivers with exit work do not have it, because `UB_STATE_OPEN` stays set until that work is done.

go-ublk cannot see that the work is pending, so it does two things about it:

- `Recover` pauses for 250 ms after `START_USER_RECOVERY`, before it sends any `FETCH_REQ`. If the work runs then, the state is still `QUIESCED` and there are no commands, `ublk_queue_reinit(ub, ublk_get_queue(ub, i));` (v6.12:2726) having cleared them, so it does nothing. A driver has the race if it lacks `UBLK_F_QUIESCE`, or at least may have it.
- If the work comes even later, the new server's device fails. `ublk-loop -recovery` then calls `Detach` and exits instead of `Close`, which would delete the device, and the next start recovers it. `TestRecoverLateQuiesceWork` runs both cases. `TestUpgradeSurvivesLateQuiesce` does the second with `ublk-loop` itself.

One gap is left. If the work runs after the first `FETCH_REQ` but before `END_USER_RECOVERY`, that command still succeeds, and the device is `LIVE` with cancelled commands that no later cancel or timeout will notice. Such a device has to be deleted. Only the pause protects against this.

### Cleaning up

`STOP_DEV` and `DEL_DEV` are safe at any point of the above, including inside the window, and neither asks who the owner is.

- `ublk_stop_dev` returns early only for `if (ub->dev_info.state == UBLK_S_DEV_DEAD)` (v6.12:1598, v6.19.14:2036, v7.4:3047). Otherwise it removes the disk with `del_gendisk(ub->ub_disk);` (v6.12:1605, v6.19.14:2041, v7.4:3052), which waits for every request. Requests the dead server held are released by the exit work, which does that part without `ub->mutex` for exactly this reason.
- `DEL_DEV` stops the device, unlinks it, and waits until the number is free: `wait_event_interruptible(ublk_idr_wq, ublk_idr_freed(idx))` (v6.12:2546, v6.19.14:3309, v7.4:5086). The exit work holds a reference, so in v6.19.14 and v7.4 `DEL_DEV` returns after it has finished.
- Anyone who still has `/dev/ublkbN` or `/dev/ublkcN` open holds a reference too, so `DEL_DEV` waits for them.

go-ublk's `DeleteDevice` uses `GET_DEV_INFO` only to learn whether the device exists. It never looks at the state or the pid, sends `STOP_DEV` and then `DEL_DEV`, and so a device in the window is deleted like any other. `TestKillLeavesNoDevice` checks this with the kernel's work held at each step, for every recovery mode, with idle, partly used and full queues.

## User recovery

1. The server dies (above) or lets go. `Detach` sends `QUIESCE_DEV` where the driver has it: `case UBLK_CMD_QUIESCE_DEV:` (v6.19.14:3865, v7.4:6033). It sets `canceling` and cancels idle commands, and the state stays `LIVE`. The device becomes `QUIESCED` when the old server closes `/dev/ublkcN`, by the same exit work as after a crash.
2. `START_USER_RECOVERY`:
   - `EINVAL` without `USER_RECOVERY`: `if (ublk_nosrv_should_stop_dev(ub))` (v6.19.14:3454, v7.4:5259), `if (!ublk_can_use_recovery(ub))` (v6.12:2702)
   - v6.12 only: `EINVAL` if no queue has been ready since the device was added or since the last `START_USER_RECOVERY`: `if (!ub->nr_queues_ready)` (v6.12:2704), which the command itself resets with `ub->nr_queues_ready = 0;` (v6.12:2729). So if a recovering server ends before it has fetched a whole queue, the command never succeeds again. It has already reset the queues, so `Recover` takes `EINVAL` on a `QUIESCED` device to mean that and carries on without it. `TestRecoverAfterUnfinishedRecovery` checks this. It does not help if that server had already mapped a queue, since only its own process may then map one: `if (current->mm != ub->mm)` (v6.12:1332), or had fetched part of one. That takes milliseconds, after which such a device has to be deleted.
   - `EBUSY` while `UB_STATE_OPEN` is set or the state is neither `QUIESCED` nor `FAIL_IO`: `if (test_bit(UB_STATE_OPEN, &ub->state) ||` (v6.12:2719, v6.19.14:3474, v7.4:5279)
   - `Recover` retries `EBUSY`. That is right for a `LIVE` device, whose exit work is still to come. A `DEAD` device never leaves that state except by `START_DEV`, so `Recover` refuses it at once.
3. The new server opens `/dev/ublkcN` and sends `FETCH_REQ` for every tag.
4. `END_USER_RECOVERY` waits for the last of them: `wait_for_completion_interruptible(&ub->completion)` (v6.12:2748, v6.19.14:3495), `if (ublk_wait_dev_ready_and_lock(ub))` (v7.4:5300). It returns `EBUSY` if the device is not recoverable by then. Otherwise it records the pid, sets `ub->dev_info.state = UBLK_S_DEV_LIVE;` (v6.12:2769, v6.19.14:3513, v7.4:5333), and releases the held requests with `blk_mq_kick_requeue_list(ub->ub_disk->queue);` (v6.12:2768, v6.19.14:3516, v7.4:5336).

## Kill points

A server process affects the disk and the kernel only through a few contacts:
control commands, opens and closes, ring submissions, completions it reaps and
backend system calls. The model calls a hook at each of them (`Kernel.OnStep`,
`internal/kmodel/step.go`), with the kernel locked, and the hook can kill the
process there. A batch of ring commands is killed before the whole batch or
after it: a signal does not stop `io_uring_enter` halfway through submitting.
These steps are not driver transitions. `TestKillAnywhere` runs the table in
[testdata/kill-points.txt](../testdata/kill-points.txt); [UPGRADE.md](UPGRADE.md)
says what it showed.

## What the model leaves out

- Batch I/O is modelled only as per-tag rules. A whole device cannot run in batch mode on it.
- Zero copy: buffer references that outlive the server, which delay the exit work (`schedule_delayed_work(&ub->exit_work, 1);` (v6.19.14:1679, v7.4:2569)), are not modelled.
- Partition scan, the `mm` check in `mmap` (so a v6.12 device whose recovering server ended between mapping a queue and fetching it looks recoverable on the model, and is not), and killing an unprivileged server whose request timed out are not modelled.
- Dispatch is one step. The driver's task work, between a request arriving and its command completing, is not a separate state, and neither are races inside a single command.
- The model's request timeout is 20 ms instead of 30 seconds.
- Three things come from outside the two files: the block layer's 30-second default, that `blk_mq_tagset_busy_iter` visits only started requests, and that an open `/dev/ublkcN` holds a reference on the device. They are general knowledge of Linux, not checked against its source here.

The model shows that go-ublk is right about the driver as written. It does not show that a kernel behaves as its source reads; `test/matrix` does that on real kernels.

## Mistakes found by running the tests on it

In go-ublk:

- `Detach` told the engines to leave as soon as `QUIESCE_DEV` returned. That command stops new dispatch but waits for one idle tag per queue, not for the requests the server has, so one already delivered and not yet looked at was dropped, and with `RecoveryQueue` or `RecoveryFailIO` the driver ended it with `EIO`. In those two modes the engines now serve what was delivered first, for at most 10 seconds.
- Queues were set up and fetched one at a time. On v6.19.14 a recovering server killed during the setup of a later queue, or one whose setup of that queue failed, left a device that could be neither recovered nor deleted (below). Every queue is now prepared before the first fetch, and abandoning a prepared queue submits nothing.
- `ublk-loop -recovery` tried to recover a device left `DEAD` by a server killed before `START_DEV` or after `STOP_DEV`. It failed after 30 seconds, on every restart. It now deletes the device and creates it again.
- `Recover` retried a `DEAD` device for 30 seconds and then asked whether the previous server was still running. It now refuses at once and says what to do.
- `ublk-loop -recovery` called `Close`, which deletes the device, when the device failed under it. After the v6.12 race above, or a `QUIESCE_DEV` from another process, the disk was intact and could have been recovered. It now lets go of it and exits.
- `Recover` went on retrying a device that was stopped or deleted while it waited. It now looks at the state before each retry.
- `Recover` failed for good on v6.12 if an earlier server had ended just after its `START_USER_RECOVERY`. It now carries on from there.
- `Recover` gave up after 30 seconds, when the v6.12 driver may only then be noticing the crash. It now waits a minute.

In the v6.12 driver: a late `quiesce_work` can stop a device that was already recovered (above).

In the v6.19.14 driver: `UBLK_IO_FLAG_CANCELED` is set on each idle tag when a server leaves, survives `START_USER_RECOVERY` (`ublk_queue_reinit`) and is cleared only when every tag of the device has been fetched (`ublk_reset_io_flags`, from `ublk_mark_io_ready`). If the recovering server dies before that, `ublk_cancel_cmd` skips the tags it fetched, its commands are never returned and `/dev/ublkcN` is never released. v7.4 clears the flag on each fetch. `TestKillDriverLimit` holds both behaviours. No real kernel has been tried.

In the hand-written fakes:

- `QUIESCE_DEV` answered `EBUSY` for any timeout under 10 ms. The driver does so only if requests stay outstanding.
- Several tests scripted `EIO` or `EBUSY` for commands that never return them (`ADD_DEV`, `SET_PARAMS`, `DEL_DEV`, `GET_FEATURES`, `GET_DEV_INFO`, `UPDATE_SIZE`). `add_cleanup_test.go` still does, because it replaces the controller itself, above the model.
- The recovery tests' fakes reported state 0, which is `DEAD`, for a device they then recovered.
- The user-copy bounds test described its device as one without user copy.
