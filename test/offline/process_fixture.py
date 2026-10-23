"""Harmless subprocess fixtures; invoked only by the cancellation tests."""
import json
import os
from pathlib import Path
import signal
import sys
import time
from unittest.mock import patch


def wait_for(path, seconds=10):
    deadline = time.monotonic() + seconds
    while not path.exists():
        if time.monotonic() >= deadline:
            raise TimeoutError(str(path))
        time.sleep(0.01)


def child(base, mode):
    role = "leader"

    def term(signum, frame):
        (base / (role + "-term")).write_text(str(signum))
        if mode == "exit" or (mode == "leader-exits" and role == "leader"):
            time.sleep(0.2)
            os._exit(0)

    signal.signal(signal.SIGTERM, term)
    signal.signal(signal.SIGINT, term)
    descendant = os.fork()
    if descendant == 0:
        role = "descendant"
    (base / (role + "-pid")).write_text(str(os.getpid()))
    while True:
        time.sleep(0.05)


def harness(base, mode, module):
    sys.path.insert(0, str(Path(module).parent))
    import offline_acceptance as acceptance
    from test_acceptance import FakeRunner
    original_killpg = os.killpg

    def killpg(pgid, signum):
        original_killpg(pgid, signum)
        if signum == signal.SIGKILL and (base / "hold-escalation").exists():
            (base / "escalation").write_text(str(pgid))
            wait_for(base / "release-escalation", 4)

    def interrupt(signum, frame):
        raise acceptance.Interrupted(f"signal {signum}")

    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, interrupt)
    fake = FakeRunner()

    def runner(argv, cwd, env, log):
        if Path(log.name).stem != "unit":
            return fake(argv, cwd, env, log)
        try:
            return acceptance.process([sys.executable, "-B", __file__, "child", str(base), mode],
                                      cwd=base, env=env, log=log)
        finally:
            pid = int((base / "leader-pid").read_text())
            try:
                result = os.waitpid(pid, os.WNOHANG)
                (base / "reaping.json").write_text(json.dumps({"already_reaped": False, "waitpid": result}))
            except ChildProcessError:
                (base / "reaping.json").write_text(json.dumps({"already_reaped": True}))

    with patch.object(acceptance.os, "geteuid", return_value=1000), \
            patch.object(acceptance.os, "killpg", side_effect=killpg):
        session = acceptance.Acceptance(base, base / "receipt", runner=runner)
        code = session.run()
    raise SystemExit(code)


if __name__ == "__main__":
    kind, directory, mode, *rest = sys.argv[1:]
    if kind == "child":
        child(Path(directory), mode)
    else:
        harness(Path(directory), mode, rest[0])
