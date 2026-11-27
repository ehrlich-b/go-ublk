"""Run a networkless Debian guest under unprivileged KVM and collect its receipt."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import socket
import subprocess
import sys

from receipt import KERNEL, ROWS, SERIAL_PREFIX, require_row_logs, serial_logs, serial_receipt, verify_measurements


SCRIPT = Path(__file__).resolve().parent
REPO = SCRIPT.parents[1]
KERNEL_IMAGE = Path("/boot") / f"vmlinuz-{KERNEL}"
MODULE = Path("/lib/modules") / KERNEL / "kernel/drivers/block/ublk_drv.ko.xz"
GO = Path("/usr/local/go/bin/go")


def allowed_host(hostname, uid):
    return hostname == "forge2-vm" and uid != 0


def cmd(args, **kwargs):
    return subprocess.check_output(args, cwd=REPO, text=True, **kwargs).strip()


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def preflight():
    host, uid = socket.gethostname(), os.geteuid()
    if not allowed_host(host, uid):
        raise ValueError("guest requires an unprivileged process on forge2-vm")
    if not os.access("/dev/kvm", os.R_OK | os.W_OK):
        raise ValueError("read/write access to /dev/kvm is required")
    for path in (KERNEL_IMAGE, MODULE, GO):
        if not path.is_file():
            raise ValueError(f"missing {path}")
    return {
        "host": host, "uid": uid, "accelerator": "kvm", "network": "none",
        "kernel": KERNEL, "kernel_sha256": digest(KERNEL_IMAGE),
        "module_sha256": digest(MODULE), "go": cmd([GO, "version"]),
    }


def require_external(path):
    path = path.resolve()
    if path == REPO or REPO in path.parents:
        raise ValueError(f"output must be outside the checkout: {path}")
    return path


def build_binary(path, head):
    env = dict(os.environ, CGO_ENABLED="0", GOFLAGS="-trimpath -p=2", GOMAXPROCS="2",
               GOOS="linux", GOARCH="amd64", GOTOOLCHAIN="local", GOPROXY="off")
    cmd([GO, "build", "-o", path, "./examples/ublk-mem"], env=env)
    build = cmd([GO, "version", "-m", path])
    elf = cmd(["readelf", "-l", "-d", path])
    if "INTERP" in elf or "(NEEDED)" in elf:
        raise ValueError("ublk-mem is not statically linked")
    settings = set(build.split())
    if not {"path", "ublk.ehrlich.dev/go-ublk/examples/ublk-mem", "CGO_ENABLED=0",
            f"vcs.revision={head}", "vcs.modified=false"}.issubset(settings):
        raise ValueError(f"unexpected ublk-mem build identity:\n{build}")
    return build


def run(packages, work, output, info):
    if cmd(["git", "status", "--porcelain", "--untracked-files=all"]):
        raise ValueError("commit guest inputs before running the guest")
    head = cmd(["git", "rev-parse", "HEAD"])
    work, output = require_external(work), require_external(output)
    work.mkdir()
    output.mkdir()
    binary = work / "ublk-mem"
    build = build_binary(binary, head)
    (output / "ublk-mem.buildinfo").write_text(build.replace(str(binary), "ublk-mem", 1) + "\n")
    initramfs = work / "initramfs.cpio.gz"
    print(f"Building initramfs for {head}", flush=True)
    subprocess.run([sys.executable, "-B", SCRIPT / "build-initramfs.py",
                    packages, binary, MODULE, initramfs], check=True)
    qemu = packages / "usr/bin/qemu-system-x86_64"
    env = dict(os.environ, LD_LIBRARY_PATH=f"{packages}/usr/lib/x86_64-linux-gnu:"
                                           f"{packages}/usr/lib/x86_64-linux-gnu/ceph")
    serial = output / "serial.log"
    args = [
        str(qemu), "-machine", "q35,accel=kvm", "-cpu", "host", "-smp", "2", "-m", "1024",
        "-display", "none", "-serial", "stdio", "-serial", f"file:{serial}",
        "-monitor", "none", "-no-reboot", "-nic", "none",
        "-L", str(packages / "usr/share/seabios"), "-L", str(packages / "usr/share/qemu"),
        "-kernel", str(KERNEL_IMAGE), "-initrd", str(initramfs),
        "-append", "console=ttyS0 rdinit=/init loglevel=1 panic=1 go_ublk_guest=1",
    ]
    info.update(runtime_commit=head, binary_sha256=digest(binary), initramfs_sha256=digest(initramfs),
                qemu=cmd([qemu, "--version"], env=env).splitlines()[0], command=args)
    (output / "inputs.json").write_text(json.dumps(info, indent=2) + "\n")
    print(f"Booting {KERNEL} with KVM and no NIC", flush=True)
    try:
        with (output / "console.log").open("wb") as console:
            process = subprocess.run(args, env=env, stdout=console, stderr=subprocess.STDOUT,
                                     stdin=subprocess.DEVNULL, timeout=240)
        qemu_exit = process.returncode
    except subprocess.TimeoutExpired:
        qemu_exit = None
    return collect_receipt(output, head, info["kernel"], qemu_exit)


def collect_receipt(output, head, kernel, qemu_exit):
    serial = output / "serial.log"
    # Preserve completed rows even if the guest or QEMU stops before its trailer.
    # This provisional receipt is never a successful qualification.
    rows = []
    prefix = SERIAL_PREFIX + "ROW="
    if serial.exists():
        for line in serial.read_text(errors="replace").splitlines():
            if not line.startswith(prefix):
                continue
            try:
                row = json.loads(line[len(prefix):])
                if (not isinstance(row, dict) or len(rows) >= len(ROWS)
                        or row.get("id") != ROWS[len(rows)]
                        or row.get("status") not in {"PASS", "FAIL"}):
                    break
                rows.append(row)
            except (ValueError, TypeError):
                break
        results = dict(version=1, runtime_commit=head, kernel=kernel, rows=rows,
                       serial_sha256=digest(serial), inputs_sha256=digest(output / "inputs.json"),
                       go_build_sha256=digest(output / "ublk-mem.buildinfo"),
                       qemu_exit=qemu_exit, guest_exit=None)
        (output / "results.json").write_text(json.dumps(results, indent=2) + "\n")
    rows, guest_exit, data = serial_receipt(serial)
    logs = serial_logs(data)
    for name, content in logs.items():
        (output / name).write_bytes(content)
    results = dict(version=1, runtime_commit=head, kernel=kernel, rows=rows,
                   serial_sha256=digest(serial), inputs_sha256=digest(output / "inputs.json"),
                   go_build_sha256=digest(output / "ublk-mem.buildinfo"),
                   qemu_exit=qemu_exit, guest_exit=guest_exit)
    (output / "results.json").write_text(json.dumps(results, indent=2) + "\n")
    for row in rows:
        print(row["id"], row["status"], row["detail"], flush=True)
        if row["status"] == "PASS":
            require_row_logs(logs, row["id"])
            verify_measurements(output, row)
    print(f"Receipt: {output / 'results.json'}")
    return int(qemu_exit != 0 or guest_exit != 0)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--preflight", action="store_true", help="check host prerequisites without booting")
    parser.add_argument("--packages", type=Path)
    parser.add_argument("--work", type=Path)
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    try:
        info = preflight()
        if args.preflight:
            print(json.dumps(info, indent=2))
            return 0
        if not all((args.packages, args.work, args.output)):
            parser.error("a guest run requires --packages, --work and --output")
        return run(args.packages.resolve(), args.work, args.output, info)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"guest harness: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
