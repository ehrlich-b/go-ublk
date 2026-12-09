"""Compare the RAM example's signal-or-device wait with its pinned baseline."""

import os
from pathlib import Path
import shlex
import shutil
import subprocess
import tempfile


BASE = "043d3dfadd63f4cab04e674939a3fbcb0a59be48"
TEST = ["nice", "-n", "10", "go", "test", "-p", "2", "-count=1", "-v", "-run", "^TestDeviceEnded$"]
PACKAGE = "./examples/ublk-mem"


def adapt(path, replacements):
    text = path.read_text()
    for old, new in replacements:
        if text.count(old) != 1:
            raise SystemExit(f"Expected exactly one baseline seam matching {old!r}")
        text = text.replace(old, new)
    path.write_text(text)


def main():
    root = Path.cwd()
    if os.geteuid() == 0:
        raise SystemExit("Run the device-free comparison as an unprivileged user")
    env = dict(os.environ, UBLK_MEM_SERVING_BASELINE="1")
    with tempfile.TemporaryDirectory(prefix="serving-baseline-", dir=root.parent) as scratch:
        archive = subprocess.check_output(["git", "archive", BASE])
        subprocess.run(["tar", "-x", "-C", scratch], input=archive, check=True)
        baseline_package = Path(scratch, PACKAGE)
        for name in ("device.go", "serving_test.go"):
            shutil.copyfile(root / PACKAGE / name, baseline_package / name)

        # Supply the shared subprocess test's factory and clock seams. Leave
        # the pinned main's signal wait, shutdown and exit code intact.
        adapt(baseline_package / "main.go", (
            ("createAndServe = ublk.CreateAndServe", "createAndServe = startMemoryDevice"),
            ("time.After(15 * time.Second)", "time.After(cleanupTimeout)"),
        ))
        adapt(baseline_package / "preflight_test.go", (
            ("(*ublk.Device, error)", "(memoryDevice, error)"),
            ('return nil, call("create")', 'return memoryDevice{}, call("create")'),
        ))
        command = [*TEST, PACKAGE]
        print(f"base={BASE} euid={os.geteuid()} (scratch archive with shared factory and clock)", flush=True)
        print("UBLK_MEM_SERVING_BASELINE=1", shlex.join(command), flush=True)
        subprocess.run(command, cwd=scratch, env=env, check=True)

    head = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
    command = [*TEST, PACKAGE]
    env["UBLK_MEM_SERVING_BASELINE"] = "0"
    print(f"candidate={head} euid={os.geteuid()}", flush=True)
    print("UBLK_MEM_SERVING_BASELINE=0", shlex.join(command), flush=True)
    subprocess.run(command, env=env, check=True)


if __name__ == "__main__":
    main()
