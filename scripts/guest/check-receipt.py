"""Validate the Debian guest receipt and its qualification document offline."""

import argparse
import json
from pathlib import Path
import re
import sys
import tarfile

from receipt import (
    KERNEL, require_row_logs, serial_logs, serial_receipt, validate_rows, verify_measurements,
)
from run import KERNEL_IMAGE, allowed_host, digest


def check(path):
    folder = path.parent
    if not (folder / "console.log").is_file():
        raise ValueError("missing console.log")
    results = json.loads(path.read_text())
    if results["version"] != 1 or results["kernel"] != KERNEL:
        raise ValueError("unexpected receipt version or kernel")
    validate_rows(results["rows"], require_pass=True)
    head = results["runtime_commit"]
    if not re.fullmatch(r"[0-9a-f]{40}", head):
        raise ValueError("expected a full runtime commit")
    for name, field in (("serial.log", "serial_sha256"), ("inputs.json", "inputs_sha256"),
                        ("ublk-mem.buildinfo", "go_build_sha256")):
        if digest(folder / name) != results[field]:
            raise ValueError(f"receipt digest mismatch for {name}")
    rows, guest_exit, chunks = serial_receipt(folder / "serial.log")
    if (rows != results["rows"] or guest_exit != 0 or results["guest_exit"] != 0
            or results["qemu_exit"] != 0):
        raise ValueError("receipt does not match a successful guest serial result")
    logs = serial_logs(chunks)
    for row in rows:
        require_row_logs(logs, row["id"])
    for name, content in logs.items():
        if (folder / name).read_bytes() != content:
            raise ValueError(f"serial log mismatch for {name}")
    inputs = json.loads((folder / "inputs.json").read_text())
    command = inputs["command"]
    if (inputs["runtime_commit"] != head or inputs["kernel"] != KERNEL
            or not allowed_host(inputs["host"], inputs["uid"])
            or inputs["network"] != "none" or inputs["accelerator"] != "kvm"
            or command[command.index("-nic") + 1] != "none"
            or command[command.index("-machine") + 1] != "q35,accel=kvm"
            or command[command.index("-kernel") + 1] != str(KERNEL_IMAGE)):
        raise ValueError("unexpected guest inputs")
    for field in ("kernel_sha256", "module_sha256", "binary_sha256", "initramfs_sha256"):
        if not re.fullmatch(r"[0-9a-f]{64}", inputs[field]):
            raise ValueError(f"expected a SHA-256 for {field}")
    build = set((folder / "ublk-mem.buildinfo").read_text().split())
    if not {f"vcs.revision={head}", "vcs.modified=false", "CGO_ENABLED=0", "GOARCH=amd64",
            "GOOS=linux", "ublk.ehrlich.dev/go-ublk/examples/ublk-mem"}.issubset(build):
        raise ValueError("unexpected ublk-mem build identity")
    for row in rows:
        verify_measurements(folder, row)
    return results


def check_document(path, results_path, results):
    lines = set(path.read_text().splitlines())
    original_path = results_path.with_name("original-results.json")
    original = json.loads(original_path.read_text())
    if {**original, "inputs_sha256": results["inputs_sha256"]} != results:
        raise ValueError("public results differ from the original measurements")
    expected = {
        f"| Runtime commit | `{results['runtime_commit']}` |",
        f"| Kernel | `{KERNEL}` |",
        f"| Receipt SHA-256 | `{digest(results_path)}` |",
        f"| Original results SHA-256 | `{digest(original_path)}` |",
        "All other kernels are unqualified.",
    }
    if not expected.issubset(lines):
        raise ValueError("qualification document does not bind the guest receipt")
    for row in results["rows"]:
        if not any(line.startswith(f"| `{row['id']}` | {row['status']} |") for line in lines):
            raise ValueError(f"qualification document is missing {row['id']}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path)
    parser.add_argument("qualification", nargs="?", type=Path,
                        help="also verify the qualification document")
    args = parser.parse_args()
    try:
        results = check(args.results)
        if args.qualification is not None:
            check_document(args.qualification, args.results, results)
        print(f"PASS: {len(results['rows'])} guest checks on {KERNEL} at {results['runtime_commit']}")
    except (OSError, ValueError, TypeError, KeyError, IndexError, tarfile.TarError) as error:
        print(f"FAIL: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
