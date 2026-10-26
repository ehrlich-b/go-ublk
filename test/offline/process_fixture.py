"""Harmless subprocess fixtures; invoked only by the cancellation tests."""
import json
import os
from pathlib import Path
import signal
import shlex
import subprocess
import sys
import time
from unittest.mock import patch


def wait_for(path, seconds=10):
    deadline = time.monotonic() + seconds
    while not path.exists():
        if time.monotonic() >= deadline:
            raise TimeoutError(str(path))
        time.sleep(0.01)


def publish_pid(base, role):
    # Existence is the readiness signal, so readers must see a complete PID.
    temporary = base / (role + "-pid.tmp")
    temporary.write_text(str(os.getpid()))
    temporary.replace(base / (role + "-pid"))


def child(base, mode):
    role = "leader"

    def term(signum, frame):
        (base / (role + "-term")).write_text(str(signum))
        if mode in ("exit", "wait-before") or (mode == "leader-exits" and role == "leader"):
            time.sleep(0.2)
            os._exit(0)

    signal.signal(signal.SIGTERM, term)
    signal.signal(signal.SIGINT, term)
    descendant = os.fork()
    if descendant == 0:
        role = "descendant"
    publish_pid(base, role)
    while True:
        time.sleep(0.05)


def harness(base, mode, module):
    sys.path.insert(0, str(Path(module).parent))
    import offline_acceptance as acceptance
    from test_acceptance import FakeRunner
    original_killpg = os.killpg
    original_group_alive = acceptance.group_alive
    wait_status = {"wait_results": []}
    injected = False

    def record_wait():
        (base / "wait-status.json").write_text(json.dumps(wait_status))

    class ObservedChild(subprocess.Popen):
        def wait(self, timeout=None):
            nonlocal injected
            if mode == "wait-before" and not injected:
                wait_for(base / "leader-pid", 5)
                wait_for(base / "descendant-pid", 5)
                injected = True
                wait_status["interrupted_returncode"] = self.returncode
                record_wait()
                os.kill(os.getpid(), signal.SIGTERM)
            code = super().wait(timeout)
            wait_status["wait_results"].append(code)
            record_wait()
            if mode.startswith("normal-wait-") and not injected:
                injected = True
                wait_status["interrupted_returncode"] = self.returncode
                record_wait()
                os.kill(os.getpid(), signal.SIGTERM)
            return code

    def group_alive(pgid):
        nonlocal injected
        if mode == "normal-inspection-nonzero" and not injected:
            injected = True
            os.kill(os.getpid(), signal.SIGTERM)
        if mode == "normal-race" and not (base / "normal-inspection").exists():
            (base / "normal-inspection").touch()
            wait_for(base / "release-inspection", 5)
        return original_group_alive(pgid)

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
        command = [sys.executable, "-B", __file__, "child", str(base), mode]
        if mode.startswith("normal-"):
            sleeper = shlex.join([sys.executable, "-B", __file__, "sleeper", str(base), mode])
            ready = shlex.join([sys.executable, "-B", __file__, "ready", str(base), mode])
            code = (23 if mode == "normal-nonzero" else
                    7 if mode in ("normal-wait-nonzero", "normal-inspection-nonzero") else 0)
            command = ["sh", "-c", f'echo $$ > {shlex.quote(str(base / "leader-pid.tmp"))}; '
                       f'mv {shlex.quote(str(base / "leader-pid.tmp"))} {shlex.quote(str(base / "leader-pid"))}; '
                       f'{sleeper} & {ready}; exit {code}']
        try:
            return acceptance.process(command, cwd=base, env=env, log=log)
        finally:
            record_wait()
            pid = int((base / "leader-pid").read_text())
            try:
                result = os.waitpid(pid, os.WNOHANG)
                (base / "reaping.json").write_text(json.dumps({"already_reaped": False, "waitpid": result}))
            except ChildProcessError:
                (base / "reaping.json").write_text(json.dumps({"already_reaped": True}))

    with patch.object(acceptance.os, "geteuid", return_value=1000), \
            patch.object(acceptance.subprocess, "Popen", ObservedChild), \
            patch.object(acceptance.os, "killpg", side_effect=killpg), \
            patch.object(acceptance, "group_alive", side_effect=group_alive):
        session = acceptance.Acceptance(base, base / "receipt", runner=runner)
        previous = {sig: signal.getsignal(sig) for sig in (signal.SIGTERM, signal.SIGINT)}
        remove = acceptance.shutil.rmtree
        save = session.save
        publication_injected = False

        def signals():
            for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGTERM, signal.SIGINT):
                os.kill(os.getpid(), sig)

        def final_cleanup(path, **kwargs):
            if mode == "normal-final-cleanup":
                signals()
            remove(path, **kwargs)

        def final_save():
            nonlocal publication_injected
            save()
            if mode == "normal-final-save" and "finished_at" in session.receipt and not publication_injected:
                publication_injected = True
                signals()

        with patch.object(acceptance.shutil, "rmtree", side_effect=final_cleanup), \
                patch.object(session, "save", side_effect=final_save):
            code = session.run()
        (base / "handlers.json").write_text(json.dumps({"restored": all(
            signal.getsignal(sig) == handler for sig, handler in previous.items())}))
    raise SystemExit(code)


if __name__ == "__main__":
    kind, directory, mode, *rest = sys.argv[1:]
    if kind == "sleeper":
        publish_pid(Path(directory), "descendant")
        while True:
            signal.pause()
    elif kind == "ready":
        wait_for(Path(directory) / "descendant-pid", 5)
    elif kind == "child":
        child(Path(directory), mode)
    else:
        harness(Path(directory), mode, rest[0])
