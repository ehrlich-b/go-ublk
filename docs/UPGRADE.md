# Upgrading a server under a live disk

A go-ublk server can be replaced while `/dev/ublkbN` stays where it is, with
applications and a mounted filesystem still on it. This page is about `main`;
where v0.3.0 differs it says so.

## What happens to the disk

The disk, its size and its number stay. I/O pauses from the moment the old
server lets go until the new one has recovered the device: requests made then
wait in the kernel. Nothing is copied or remounted.

## What the server needs

- A device created with `Recovery: ublk.RecoveryReissue`. No mode can be added
  later. Reissue is the mode in which a request the old server did not finish is
  given to the new one instead of failing.
- A way to find the device again: a fixed `DeviceID`, or `DeviceParams.Tag`.
- The start-up and shutdown pattern in
  [the deployment guide](../site/content/go-ublk/deployment.md): at start,
  recover the device if it exists and can be recovered, else delete it and create
  it; on a failed device, `Detach` and exit instead of `Close`.
- The same backing store, at the same size.

`ublk-loop -recovery -id=N` does all of this.

## Steps, with ublk-loop under systemd

With the [units](../examples/systemd/) installed and `ublk-loop@0` running:

**Unrun guest example.** The offline documentation check does not execute this recipe.

```bash
make build
sudo install -m 0755 bin/ublk-loop /usr/local/bin/ublk-loop.new
sudo cp -p /usr/local/bin/ublk-loop /usr/local/bin/ublk-loop.old
sudo mv /usr/local/bin/ublk-loop.new /usr/local/bin/ublk-loop   # a rename: the running binary is not overwritten
sudo systemctl kill -s SIGUSR2 ublk-loop@0
systemctl status ublk-loop@0                                    # active, with a new main PID
```

`SIGUSR2` makes the running server call `Detach` and exit; `Restart=always`
starts the installed binary, which recovers the device. To go back, rename
`ublk-loop.old` into place and send `SIGUSR2` again.

The server that lets go is the old one, so what its `Detach` does applies to the
upgrade. In v0.3.0, on kernels 6.16 and later, `Detach` can drop requests the
kernel had already delivered. With `RecoveryReissue` (which `ublk-loop` uses)
the kernel hands those to the new server and nothing is lost. With
`RecoveryQueue` or `RecoveryFailIO` they fail with `EIO`. `main` serves them
before letting go in those two modes, **for at most 10 seconds**: a backlog that
takes longer (slow storage, most easily with inline dispatch) is cut off, and
what is still unserved fails with `EIO`. To lose nothing there, stop or slow the
writers first, or use `RecoveryReissue`.

## If the server crashes instead

The kernel holds the I/O, systemd restarts the service and the new server
recovers the device. Requests the dead server had are reissued. A flush or FUA
write that was acknowledged is as durable as your backend made it.

## Rules for the backend

- A write is acknowledged when the backend call returns. Do not keep
  acknowledged writes only in the server's memory: they end with the process. A
  cache is fine if what it holds is safe outside the process (the page cache is),
  with `Flush` and `WriteAtFUA` making it durable.
- A write may arrive twice, at the old server and again at the new one. Block
  writes are idempotent; anything you build around them must be too.
- A dying server can leave a write half done. It was not acknowledged, and it is
  reissued whole.

## Older kernels

- **Before 6.16** there is no `QUIESCE_DEV`, so `Detach` cannot drain. Reissue
  mode still loses nothing. The driver can also be late to quiesce after the old
  server leaves and fail the new one; with the pattern above it restarts once
  more and the disk stays (seen on the model, described in
  [KERNEL-MODEL.md](KERNEL-MODEL.md)).
- **6.12 and similar:** a new server killed after it has mapped a queue and
  before it has fetched that queue leaves a device that cannot be recovered.
  That is in the driver.

## Do not kill a server while it is recovering

On **v6.19.14** a new server that dies after fetching one queue and before
fetching the next leaves the disk stuck: nobody can recover or delete it, its
I/O never completes, and only a reboot clears it. The driver keeps a per-request
"canceled" mark from the previous server until every queue is fetched, and then
never releases the dead server's device file. v7.4 clears the mark on each fetch
and recovers. Other versions have not been checked.

go-ublk prepares every queue before it sends the first fetch, so the window is
the time between two system calls. In v0.3.0 it includes the whole setup of each
later queue, and a `Recover` that fails there with an error leaves the disk
stuck as well. A device with one queue and one thread per queue has no
window. For a supervisor: give the server's start a timeout longer than the
minute `Recover` may wait, and do not restart or `SIGKILL` a server that is
still starting.

## What was tested, and what was not

Tested on a model of the driver written from its source (v6.12, v6.19.14 and
v7.4), with go-ublk's real control plane and queue engines and a file held in
memory (a memfd) as the disk. A "server process" there is a simulated process
inside the test binary.

- `TestKillAnywhere`: a server killed at 1379 named points, listed in
  [testdata/kill-points.txt](../testdata/kill-points.txt), while serving reads,
  writes, FUA writes and flushes, during hand-offs, during recovery, at first
  start and at the final stop. Every acknowledged write read back, no request was
  answered twice and no device was left. The one exception is the v6.19.14
  window above, pinned in `TestKillDriverLimit` and not counted in the 1379.
- `TestKillRandom`: the same checks with the server killed at whatever its nth
  step happens to be, half the time the next server too. It found nothing the
  table had not. Run it with
  `GOUBLK_KILL_RANDOM=300 go test -count=1 . -run TestKillRandom`.
- `TestHandoffUnderLoad`: ten hand-offs during a steady stream, with the same
  data at the end as without them.

```bash
GOUBLK_KMODEL=1 go test -race -count=1 . -run 'TestKill|TestHandoffUnderLoad' -timeout 2h
```

Not tested: any real kernel for these points, batch I/O, zero copy, power loss,
the driver's task work and races inside one control command, and a new version
taking over from v0.3.0. A kill after a v6.12 server has mapped a queue and
before it has fetched it would pass on the model, which lacks the driver's
check; a real v6.12 cannot recover from it. Those points are listed apart, not
run and not counted.

## Proving it on a real kernel

On a disposable host with `ublk_drv` loaded. **It has not been run for this
page.**

**Unrun guest example.** The offline documentation check does not execute this recipe.

```bash
make suite && sudo ./bin/ublk-suite -run '^recovery/(kill-and-recover|detach-handoff)$'
```

One test `SIGKILL`s a real server process under a verifying writer and recovers
the device; the other hands it over with `Detach`. Expected on stdout, with exit
status 0 (durations vary):

```
{"test":"recovery/kill-and-recover","status":"pass","duration_s":N}
{"test":"recovery/detach-handoff","status":"pass","duration_s":N}
```

A kernel without the feature reports `"status":"skip"` and also exits 0: a skip
proves nothing. Both tests use `RecoveryReissue`, so neither exercises the
`Detach` fix for the other modes.
