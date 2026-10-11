#!/usr/bin/env python3
"""Exercise the shipped loop example only in the disposable v0.3 guest packet."""
import array
import ctypes
import errno
import fcntl
import json
import os
from pathlib import Path
import signal
import struct
import subprocess
import sys
import threading
import time


def run(*args):
    subprocess.run(args, check=True, timeout=30)


def main():
    if os.geteuid() != 0 or os.environ.get("GO_UBLK_DISPOSABLE_TEST") != "1":
        raise RuntimeError("root and disposable-guest guard required")
    receipt = Path(sys.argv[1]).resolve()
    image = receipt / "loop.img"
    mount = receipt / "mount"
    mount.mkdir()
    block = Path("/dev/ublkb0")
    char = Path("/sys/class/ublk-char/ublkc0")
    children, logs = [], []
    mounted = False
    stop = threading.Event()
    errors = []
    writer = None

    def start(path, zero_copy=False):
        log = open(receipt / f"loop-{len(children)}.log", "wb")
        logs.append(log)
        args = [str(Path("bin/ublk-loop").resolve()), "-file", str(path), "-id", "0",
                "-queues", "2", "-depth", "32", "-recovery", "-verbose"]
        if zero_copy:
            args.append("-zero-copy")
        p = subprocess.Popen(args, stdout=log, stderr=subprocess.STDOUT)
        children.append(p)
        deadline = time.monotonic() + 45
        while time.monotonic() < deadline:
            if p.poll() is not None:
                raise RuntimeError(f"loop startup exited {p.returncode}; inspect {log.name}")
            if b"Press Ctrl+C" in Path(log.name).read_bytes():
                assert block.is_block_device()
                proc = Path("/proc") / str(p.pid)
                (receipt / f"loop-{len(children)-1}-resources.json").write_text(json.dumps({
                    "pid": p.pid, "fd_count": len(list((proc / "fd").iterdir())),
                    "map_count": len((proc / "maps").read_text().splitlines()),
                }))
                return p
            time.sleep(0.1)
        raise TimeoutError("loop startup/recovery did not finish")

    def allocation_check(path):
        # BLKZEROOUT requests allocation-preserving zeroing. The native adapter
        # and fake-ring flag tests separately check that NOUNMAP is not lost.
        pattern = b"\xcd" * (2 << 20)
        with open(block, "r+b", buffering=0) as f:
            assert os.pwrite(f.fileno(), pattern, 4 << 20) == len(pattern)
            os.fsync(f.fileno())
            before = path.stat().st_blocks
            assert before > 0, "Backing range was not preallocated"
            fcntl.ioctl(f.fileno(), 0x127F, array.array("Q", [4 << 20, 1 << 20]))
            os.fsync(f.fileno())
            got = os.pread(f.fileno(), len(pattern), 4 << 20)
            assert got == bytes(1 << 20) + pattern[1 << 20:], "Zeroes/guard mismatch"
            after = path.stat().st_blocks
            assert after >= before, f"NOUNMAP lost allocation: {before} -> {after}"
            print(f"allocation retained: {before} -> {after} blocks", flush=True)

    def empty():
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            if not block.exists() and not char.exists():
                return
            time.sleep(0.1)
        raise RuntimeError("loop close left device 0 registered")

    try:
        with open(image, "wb") as f:
            f.truncate(64 << 20)
            os.posix_fallocate(f.fileno(), 0, 64 << 20)
        p = start(image)
        allocation_check(image)
        run("mkfs.ext4", "-q", "-F", str(block))
        run("mount", str(block), str(mount))
        mounted = True
        data_path = mount / "acknowledged.bin"
        shadow = bytearray(2 << 20)
        fd = os.open(data_path, os.O_CREAT | os.O_RDWR | os.O_DSYNC, 0o600)
        written = [0]
        try:
            assert os.write(fd, shadow) == len(shadow)
            def write():
                n = 0
                try:
                    while not stop.is_set():
                        offset = (n % 512) * 4096
                        payload = struct.pack("<Q", n + 1) * 512
                        assert os.pwrite(fd, payload, offset) == len(payload)
                        shadow[offset:offset + 4096] = payload
                        n += 1
                        written[0] = n
                except BaseException as e:
                    errors.append(e)
            writer = threading.Thread(target=write, daemon=True)
            writer.start()
            time.sleep(1)
            assert written[0] > 0 and not errors, "Mounted writer never made progress"
            p.send_signal(signal.SIGUSR2)
            assert p.wait(timeout=45) == 0, "Detach failed"
            assert block.is_block_device(), "Detach removed the block device"
            p = start(image)
            before = written[0]
            time.sleep(1)
            assert written[0] > before and not errors, "Writer did not resume after detach"
            p.kill()
            assert p.wait(timeout=5) == -signal.SIGKILL
            p = start(image)
            before = written[0]
            time.sleep(1)
            assert written[0] > before and not errors, "Writer did not resume after crash"
            stop.set()
            writer.join(timeout=30)
            assert not writer.is_alive() and not errors, f"Writer hung/failed: {errors}"
            os.fsync(fd)
            os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
            assert os.pread(fd, len(shadow), 0) == shadow, "Acknowledged data changed after handoffs"
            print(f"verified {written[0]} acknowledged writes across both handoffs", flush=True)
        finally:
            # A stuck writer owns its fd until guest reset; never close beneath it.
            if writer is None or not writer.is_alive():
                os.close(fd)
        run("umount", str(mount))
        mounted = False
        run("e2fsck", "-fn", str(block))
        p.send_signal(signal.SIGTERM)
        assert p.wait(timeout=25) == 0, "Close failed or exceeded loop backstop"
        empty()
        print("PASS loop mounted detach/crash recovery, acknowledged bytes and clean Close", flush=True)

        if (receipt / "zero-copy-qualified.txt").read_text() == "yes":
            tmpfs = Path("/dev/shm") / f"go-ublk-v03-{os.getpid()}.img"
            try:
                with open(tmpfs, "wb") as f:
                    f.truncate(64 << 20)
                    os.posix_fallocate(f.fileno(), 0, 64 << 20)
                    libc = ctypes.CDLL(None, use_errno=True)
                    libc.fallocate.argtypes = [ctypes.c_int, ctypes.c_int, ctypes.c_longlong, ctypes.c_longlong]
                    result = libc.fallocate(f.fileno(), 0x11, 0, 4096)  # KEEP_SIZE | ZERO_RANGE
                    assert result == -1 and ctypes.get_errno() == errno.EOPNOTSUPP, "tmpfs did not force unsupported ZERO_RANGE"
                p = start(tmpfs, zero_copy=True)
                allocation_check(tmpfs)
                p.send_signal(signal.SIGTERM)
                assert p.wait(timeout=25) == 0
                empty()
                print("PASS zero-copy forced ZERO_RANGE failure without deallocation", flush=True)
            finally:
                # Leave backing storage available if the server is still alive.
                if all(c.poll() is not None for c in children):
                    tmpfs.unlink(missing_ok=True)
        else:
            print("SKIP zero-copy allocation test: feature unavailable; no zero-copy qualification", flush=True)
        assert all(c.poll() is not None and not Path(f"/proc/{c.pid}").exists() for c in children), "A loop process retained fds/mappings"
    finally:
        stop.set()
        # On failure retain mounted devices, server processes and backing files
        # for diagnosis. Do not delete or kill a server beneath a mounted writer.
        for log in logs:
            log.close()
        if mounted or any(c.poll() is None for c in children):
            print("FAIL retains device 0/server/mount for diagnosis; reset this disposable guest", flush=True)


if __name__ == "__main__":
    main()
