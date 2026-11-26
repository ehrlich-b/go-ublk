"""PID 1 payload for the disposable guest."""

import base64
import json
import os
from pathlib import Path
import signal
import subprocess
import tarfile
import termios
import time

from receipt import (
    CRC_BYTES, KERNEL, ROWS, SERIAL_PREFIX, matches_device_pair, require_devices_before_reap,
    verify_fio,
)


SERVER = "/bin/ublk-mem"
FIO = "/usr/bin/fio"
BUSYBOX = "/bin/busybox"
EXPORT = Path("/export")


def emit(serial, key, value):
    print(SERIAL_PREFIX + key + "=" + str(value), file=serial, flush=True)


def devices():
    return sorted(str(path) for pattern in ("ublkb*", "ublkc*")
                  for path in Path("/dev").glob(pattern) if path.name != "ublk-control")


def await_value(probe, limit, description):
    deadline = time.monotonic() + limit
    while time.monotonic() < deadline:
        value = probe()
        if value is not None:
            return value
        time.sleep(0.05)
    raise RuntimeError(f"timed out waiting for {description}")


def require_empty(detail):
    detail["devices_after"] = await_value(lambda: [] if not devices() else None,
                                          5, "ublk nodes to disappear")


def start_server(name, queues, size, log):
    server = subprocess.Popen([SERVER, f"--size={size}M", f"--queues={queues}"],
                              stdout=log, stderr=subprocess.STDOUT)

    def ready():
        if server.poll() is not None:
            raise RuntimeError(f"server exited before publishing its device ({server.returncode})")
        text = (EXPORT / f"{name}.server.log").read_text()
        nodes = devices()
        for block in nodes:
            if f"Device created: {block}\n" in text and "] device created successfully" in text:
                if f"\nQueues: {queues}, " in text and matches_device_pair(block, nodes):
                    return block, nodes
        return None

    try:
        block, nodes = await_value(ready, 10, "server and both device nodes")
    except Exception:
        stop_process(server)
        raise
    return server, block, nodes


def stop_process(process):
    if process is not None and process.poll() is None:
        process.kill()
        process.wait(timeout=5)


def start_fio(name, block, size, extra, log):
    return subprocess.Popen([
        FIO, f"--name={name}", f"--filename={block}", f"--size={size}M",
        "--direct=1", "--ioengine=libaio", "--iodepth=16", "--bs=64k", "--rw=write",
        "--output-format=json", f"--output={EXPORT / (name + '.fio.json')}", *extra,
    ], stdout=log, stderr=subprocess.STDOUT)


def verify(name, block, size):
    with (EXPORT / f"{name}.fio.log").open("wb") as log:
        fio = start_fio(name, block, size,
                        ["--verify=crc32c", "--do_verify=1", "--verify_fatal=1"], log)
        try:
            if fio.wait(timeout=40):
                raise RuntimeError(f"fio verification exited {fio.returncode}")
        finally:
            stop_process(fio)
    verify_fio(EXPORT / f"{name}.fio.json", name)


def shutdown_during_io(name, server, block, size, detail):
    stat = Path("/sys/class/block") / Path(block).name / "stat"

    def completed():
        return int(stat.read_text().split()[4])  # completed writes

    with (EXPORT / f"{name}.fio.log").open("wb") as log:
        fio = start_fio(name, block, size, ["--time_based=1", "--runtime=30"], log)
        try:
            before = await_value(lambda: completed() or None, 10, "fio writes")
            after = await_value(lambda: count if (count := completed()) > before else None,
                                5, "advancing completed writes")
            if fio.poll() is not None:
                raise RuntimeError("fio exited before SIGTERM")
            detail.update(completed_before=before, completed_after=after,
                          fio_running_at_signal=True)
            signal_server(server, signal.SIGTERM, detail)
            require_empty(detail)
            detail["fio_exit"] = fio.wait(timeout=5)
        finally:
            stop_process(fio)


def signal_server(server, sig, detail):
    if server.poll() is not None:
        raise RuntimeError(f"server exited before {sig.name}")
    server.send_signal(sig)
    status = server.wait(timeout=20)
    detail.update(signal=sig.name, server_exit=status)
    expected = 0 if sig == signal.SIGTERM else -sig
    if status != expected:
        raise RuntimeError(f"server exited {status} after {sig.name}")


def reap(name, detail):
    detail["devices_after_kill"] = devices()
    require_devices_before_reap(detail["devices_after_kill"])
    with (EXPORT / f"{name}.reap.log").open("wb") as log:
        command = [SERVER, "--del=all"]
        detail["reap_command"] = [Path(command[0]).name, command[1]]
        detail["reap_exit"] = subprocess.run(command, stdout=log, stderr=subprocess.STDOUT,
                                             timeout=15).returncode
    if detail["reap_exit"]:
        raise RuntimeError(f"reaper exited {detail['reap_exit']}")
    require_empty(detail)


def exercise(name, serial):
    queues = 1 if name == "verify-q1" else 2
    size = CRC_BYTES.get(name, 32 << 20) >> 20
    detail = {"queues": queues}
    server = None
    status = "FAIL"
    try:
        if devices():
            raise RuntimeError("unexpected nodes at the start of the check")
        with (EXPORT / f"{name}.server.log").open("wb") as log:
            server, block, nodes = start_server(name, queues, size, log)
            detail.update(server_pid=server.pid, block=block, devices_before=nodes)
            if name in CRC_BYTES:
                verify(name, block, size)
                signal_server(server, signal.SIGTERM, detail)
                require_empty(detail)
            elif name == "sigterm-under-io":
                shutdown_during_io(name, server, block, size, detail)
            else:
                signal_server(server, signal.SIGKILL, detail)
                reap(name, detail)
        status = "PASS"
    except (OSError, ValueError, KeyError, TypeError, RuntimeError, subprocess.SubprocessError) as error:
        detail.update(error=str(error), devices_after_failure=devices())
        try:
            stop_process(server)
        except subprocess.TimeoutExpired as cleanup_error:
            detail["cleanup_error"] = str(cleanup_error)
    emit(serial, "ROW", json.dumps({"id": name, "status": status, "detail": detail}, sort_keys=True))
    return status == "PASS"


def main():
    if os.getpid() != 1 or os.geteuid() != 0 or "go_ublk_guest=1" not in Path("/proc/cmdline").read_text().split():
        raise SystemExit("the payload requires the disposable guest")
    release = os.uname().release
    if release != KERNEL:
        raise SystemExit("unexpected kernel")
    EXPORT.mkdir()
    with (EXPORT / "guest.log").open("wb") as log:
        for args in ([BUSYBOX, "insmod", "/ublk_drv.ko"], [FIO, "--version"]):
            result = subprocess.run(args, stdout=log, stderr=subprocess.STDOUT)
            if result.returncode:
                print((EXPORT / "guest.log").read_text(), flush=True)
                raise SystemExit(f"guest setup failed: {args[1]}")
    # Keep receipt records off ttyS0, where kernel messages can interrupt a write.
    fd = os.open("/dev/ttyS1", os.O_WRONLY | os.O_NOCTTY | os.O_NONBLOCK)
    with os.fdopen(fd, "w") as serial:
        os.set_blocking(fd, True)
        emit(serial, "KERNEL", release)
        outcomes = [exercise(name, serial) for name in ROWS]
        archive = Path("/evidence.tar.gz")
        with tarfile.open(archive, "w:gz") as output:
            for path in sorted(EXPORT.iterdir()):
                output.add(path, arcname=path.name)
        with archive.open("rb") as data:
            while chunk := data.read(384):
                emit(serial, "DATA", base64.b64encode(chunk).decode())
        emit(serial, "EXIT", int(not all(outcomes)))
        termios.tcdrain(serial.fileno())
    os.execv(BUSYBOX, [BUSYBOX, "poweroff", "-f"])


if __name__ == "__main__":
    main()
