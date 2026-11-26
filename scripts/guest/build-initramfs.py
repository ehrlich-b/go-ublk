"""Stage Debian guest commands and write an initramfs without privilege."""

import argparse
import lzma
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


SCRIPT = Path(__file__).resolve().parent
LIB = Path("usr/lib/x86_64-linux-gnu")
PYTHON_LIB = Path("usr/lib/python3.13")


def stage(root, packages, binary, module):
    for name in ("bin", "dev", "proc", "sys", "tmp", "usr/bin"):
        (root / name).mkdir(parents=True, exist_ok=True)
    (root / "tmp").chmod(0o1777)
    (root / "lib").symlink_to("usr/lib")
    (root / "lib64").symlink_to("usr/lib64")
    shutil.copytree(packages / "usr/lib64", root / "usr/lib64", symlinks=True)
    shutil.copytree(packages / PYTHON_LIB, root / PYTHON_LIB, symlinks=True)
    shutil.copy2(packages / "usr/bin/busybox", root / "bin/busybox")
    shutil.copy2(binary, root / "bin/ublk-mem")
    (root / LIB).mkdir(parents=True)
    tools = ("usr/bin/python3.13", "usr/bin/fio")
    for name in tools:
        shutil.copy2(packages / name, root / name)
    # Resolve the loader closure of fio, Python and its dynamic stdlib modules
    # with the staged Debian loader. Reject library lookups outside the staging tree.
    loader = packages / LIB / "ld-linux-x86-64.so.2"
    inputs = [packages / name for name in tools]
    inputs.extend(sorted((packages / PYTHON_LIB / "lib-dynload").glob("*.so")))
    shutil.copy2(loader, root / LIB / loader.name)
    for path in inputs:
        output = subprocess.check_output([
            loader, "--inhibit-cache", "--library-path", f"{packages / LIB}:{packages / LIB / 'ceph'}",
            "--list", path,
        ], text=True)
        for line in output.splitlines():
            if "=>" in line:
                library = Path(line.split("=>", 1)[1].strip().split()[0])
                if not library.resolve().is_relative_to(packages / LIB):
                    raise ValueError(f"host library fallback for {path.name}: {line.strip()}")
                target = root / library.relative_to(packages)
                if not target.exists():
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copy2(library, target)
    (root / "ublk_drv.ko").write_bytes(lzma.decompress(module.read_bytes()))
    for name in ("exercise.py", "receipt.py", "init"):
        shutil.copy2(SCRIPT / name, root / name)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("packages", type=Path)
    parser.add_argument("binary", type=Path)
    parser.add_argument("module", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="initramfs-", dir=args.output.parent) as workspace:
        root = Path(workspace) / "root"
        stage(root, args.packages.resolve(), args.binary, args.module)
        cpio = Path(workspace) / "image.cpio"
        subprocess.run([sys.executable, "-B", SCRIPT.parents[1] / "test/matrix/mkcpio.py",
                        cpio, root], check=True)
        with args.output.open("xb") as output:
            subprocess.run(["gzip", "-n", "-3", "-c", cpio], stdout=output, check=True)


if __name__ == "__main__":
    main()
