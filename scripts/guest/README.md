# Disposable Debian guest receipt

The harness runs on an unprivileged `forge2-vm` host with read/write access to
`/dev/kvm`. It boots `/boot/vmlinuz-6.12.115+deb13.1-cloud-amd64` and stages the
matching `ublk_drv.ko.xz` in the initramfs. QEMU uses KVM, two vCPUs, serial
output and no network interface or disks. The guest's PID 1 mounts the guest
filesystems and loads the module there. The host only builds files and runs QEMU.

From a clean checkout, stage a Debian trixie package cache containing QEMU,
SeaBIOS, BusyBox static, fio, Python 3.13 and their dependencies. A cache of
`.deb` files can be unpacked without installing packages. The Go module cache
must already contain `golang.org/x/sys v0.28.0`.

```sh
nice -n 10 bash scripts/guest/fetch.sh /path/to/deb-cache ../guest-packages
nice -n 10 python3 -B scripts/guest/run.py --preflight
nice -n 10 python3 -B scripts/guest/run.py --packages ../guest-packages \
  --work ../guest-work --output ../evidence/guest
```

Use new work and output directories for every attempt. The build uses
`/usr/local/go/bin/go`, `CGO_ENABLED=0`, `GOFLAGS="-trimpath -p=2"` and
`GOMAXPROCS=2`. The runner records the source revision embedded in the static
`ublk-mem` binary, input hashes and QEMU arguments. The guest writes receipt
records to `ttyS1` (`serial.log`). Kernel console output on `ttyS0` and QEMU
diagnostics go to `console.log`. The runner extracts guest fio and server logs
from the receipt stream and writes one row per check. Failures stay in the
receipt and cause a nonzero exit.

The two queue-count rows each write and verify 256 MiB with fio CRC32C. The
shutdown row observes advancing completed writes in the block device's sysfs
counters, signals only the live server and verifies its exit and node removal.
Each of the ten crash rows kills the server, runs `ublk-mem --del=all` and
checks both node types. A fresh server then writes and verifies 32 MiB.

Run the offline check of the published receipt and its unit tests from the checkout root.

```sh
nice -n 10 python3 -B scripts/guest/check-receipt.py \
  testdata/debian-6.12.115/results.json docs/QUALIFICATION.md
nice -n 10 python3 -B -m unittest discover -s scripts/guest -p 'test_*.py' -v
```

To check a fresh passing run, pass its `results.json` without the qualification
document argument.

The runner and initramfs staging are adapted from lib-ublk's disposable guest
tools. The initramfs archive uses this repository's existing `test/matrix/mkcpio.py`.
