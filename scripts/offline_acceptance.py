#!/usr/bin/env python3
"""Device-free source acceptance, never a release approval. Python 3.12+."""

import argparse
from contextlib import ExitStack
import hashlib
import io
import json
import os
from pathlib import Path
import platform
import re
import shutil
import signal
import stat
import subprocess
import sys
import tarfile
import time
from datetime import datetime, timezone


# Preserve the existing release contract and the testing page's live cells.
# These are descriptions for the release owner, never executable by this tool.
LIVE_GATES = [
    ("release-check", "make release-check", "Makefile"),
    ("kernel-matrix", "make matrix-run", "test/matrix/README.md"),
    ("kernel-integration", "make test-integration", "Makefile"),
    ("large-io", "GO_UBLK_DISPOSABLE_TEST=1 make test-large-io-kernel", "docs/VM_TESTING.md"),
    ("guest-unit", "make vm-test-unit", "Makefile"),
    ("e2e", "make vm-e2e", "Makefile"),
    ("simple-e2e", "make vm-simple-e2e", "Makefile"),
    ("integrity-sweep", "make vm-verify", "Makefile"),
    ("example-backends", "make vm-loop-e2e", "Makefile"),
    ("teardown-churn", "scripts/vm-churn.sh", "site/content/go-ublk/testing.md"),
    ("crash-consistency", "make vm-crash", "docs/VM_TESTING.md"),
    ("guest-powerfail", "make vm-powerfail", "docs/VM_TESTING.md"),
    ("shutdown-storm", "make vm-shutdown-storm STORM_ARM=arm-unit", "Makefile"),
    ("systemd-recovery-soak", "make vm-soak", "site/content/go-ublk/releases.md"),
    ("stress", "make vm-stress", "Makefile"),
    ("performance", "make vm-benchmark", "site/content/go-ublk/testing.md"),
    ("vm-fuzz", "make vm-fuzz", "Makefile"),
    ("host-power-cut", None, "site/content/go-ublk/roadmap.md"),
    ("extended-soak-pressure", None, "site/content/go-ublk/roadmap.md"),
    ("unprivileged-e2e", None, "site/content/go-ublk/roadmap.md"),
    ("recovery-mode-coverage", None, "site/content/go-ublk/testing.md"),
    ("tag-ci-publication", None, "site/content/go-ublk/releases.md"),
]


def now():
    return datetime.now(timezone.utc).isoformat()


class Evidence:
    """Read and create evidence relative to pinned, no-follow directories."""

    directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC

    def __init__(self, output, create=False):
        self.create = create
        self.ancestry = []
        self.owned_receipt = None
        self.output = Path(output)
        self.stack = ExitStack()
        self.directories = {}

    def _directory(self, name, parent=None):
        fd = os.open(name, self.directory_flags, dir_fd=parent)
        self.stack.callback(os.close, fd)
        return fd

    def __enter__(self):
        try:
            # Do not resolve(): even an ancestor link must fail. Walk from /
            # with openat so renames cannot redirect an already pinned parent.
            absolute = self.output.absolute()
            if self.create and len(absolute.parts) == 1:
                raise FileExistsError(str(absolute))
            fd = self._directory(absolute.anchor)
            for index, part in enumerate(absolute.parts[1:], 1):
                parent = fd
                if self.create and index == len(absolute.parts) - 1:
                    os.mkdir(part, mode=0o700, dir_fd=parent)
                fd = self._directory(part, parent)
                self.ancestry.append((parent, part, fd))
            self.directories[()] = fd
            return self
        except BaseException:
            self.stack.close()
            raise

    def __exit__(self, *error):
        self.close()
        return False

    def _parent(self, relative):
        path = Path(relative)
        if path.is_absolute() or not path.parts or ".." in path.parts:
            raise ValueError(f"invalid artifact path: {relative}")
        parts = path.parts
        for index in range(1, len(parts)):
            key = parts[:index]
            if key not in self.directories:
                self.directories[key] = self._directory(parts[index - 1],
                                                        self.directories[key[:-1]])
        return self.directories[parts[:-1]], parts[-1]

    def close(self):
        if self.owned_receipt is not None:
            os.close(self.owned_receipt)
            self.owned_receipt = None
        self.stack.close()

    def __del__(self):
        self.close()

    @staticmethod
    def _same(left, right):
        return (left.st_dev, left.st_ino) == (right.st_dev, right.st_ino)

    def check_directories(self):
        # Detect replacement before handing a descriptor to a runner. The
        # descriptors themselves remain safe even if a rename races this check.
        edges = self.ancestry + [(self.directories[key[:-1]], key[-1], fd)
                                 for key, fd in self.directories.items() if key]
        for parent, name, fd in edges:
            current = os.stat(name, dir_fd=parent, follow_symlinks=False)
            if not stat.S_ISDIR(current.st_mode) or not self._same(current, os.fstat(fd)):
                raise OSError(f"evidence directory replaced: {name}")

    def mkdir(self, relative):
        self.check_directories()
        parent, name = self._parent(relative)
        os.mkdir(name, mode=0o700, dir_fd=parent)
        created = os.stat(name, dir_fd=parent, follow_symlinks=False)
        fd = self._directory(name, parent)
        if not stat.S_ISDIR(created.st_mode) or not self._same(created, os.fstat(fd)):
            raise OSError(f"evidence directory replaced during open: {relative}")
        self.directories[Path(relative).parts] = fd
        self.check_directories()

    def _check_file(self, relative, fd):
        parent, name = self._parent(relative)
        current = os.stat(name, dir_fd=parent, follow_symlinks=False)
        pinned = os.fstat(fd)
        if (not stat.S_ISREG(current.st_mode) or not stat.S_ISREG(pinned.st_mode) or
                current.st_nlink != 1 or pinned.st_nlink != 1 or
                not self._same(current, pinned)):
            raise OSError(f"evidence file replaced or aliased: {relative}")
        self.check_directories()

    def create_file(self, relative):
        self.check_directories()
        parent, name = self._parent(relative)
        fd = os.open(name, os.O_RDWR | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW |
                     os.O_NONBLOCK | os.O_CLOEXEC, 0o600, dir_fd=parent)
        try:
            self._check_file(relative, fd)
            # Preserve the descriptive log.name used by command fixtures;
            # opener returns our checked fd and never opens that path.
            return open(self.output / relative, "wb", opener=lambda path, flags: fd)
        except BaseException:
            os.close(fd)
            raise

    def write(self, relative, data):
        """Create once and retain/hash bytes through the same checked inode."""
        with self.create_file(relative) as stream:
            fd = stream.fileno()
            self._check_file(relative, fd)
            stream.write(data)
            stream.flush()
            self._check_file(relative, fd)
            # Do not reopen a path to record a possibly substituted file.
            os.lseek(fd, 0, os.SEEK_SET)
            with os.fdopen(os.dup(fd), "rb") as retained:
                actual = retained.read()
            self._check_file(relative, fd)
            if actual != data:
                raise OSError(f"retained evidence bytes changed: {relative}")
            return actual

    def _check_receipt(self):
        if self.owned_receipt is None:
            if self.exists("handoff.json"):
                raise OSError("unexpected handoff.json")
        else:
            self._check_file("handoff.json", self.owned_receipt)

    def publish(self, data):
        self.check_directories()
        self._check_receipt()
        parent = self.directories[()]
        with self.create_file("handoff.json.tmp") as stream:
            fd = stream.fileno()
            try:
                stream.write(data)
                stream.flush()
                self._check_file("handoff.json.tmp", fd)
                self._check_receipt()
                # Replacement changes the directory entry, never the bytes of
                # an existing target or an alias outside the packet.
                os.replace("handoff.json.tmp", "handoff.json",
                           src_dir_fd=parent, dst_dir_fd=parent)
                self._check_file("handoff.json", fd)
                retained = os.dup(fd)
                if self.owned_receipt is not None:
                    os.close(self.owned_receipt)
                self.owned_receipt = retained
            finally:
                # Only remove our own failed temporary, never an attack leaf.
                try:
                    current = os.stat("handoff.json.tmp", dir_fd=parent, follow_symlinks=False)
                    if self._same(current, os.fstat(fd)) and current.st_nlink == 1:
                        os.unlink("handoff.json.tmp", dir_fd=parent)
                except FileNotFoundError:
                    pass

    def exists(self, relative):
        parent, name = self._parent(relative)
        try:
            os.stat(name, dir_fd=parent, follow_symlinks=False)
            return True  # Even a dangling work/ link invalidates cleanup.
        except FileNotFoundError:
            return False

    def read(self, relative):
        parent, name = self._parent(relative)
        try:
            # NONBLOCK prevents a FIFO open from hanging before fstat rejects it.
            fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC,
                         dir_fd=parent)
            with os.fdopen(fd, "rb") as stream:
                if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
                    raise ValueError(f"missing regular artifact: {relative}")
                return stream.read()
        except OSError as error:
            raise ValueError(f"missing regular artifact: {relative}: {error}") from error


def digest(path):
    with Evidence(path.parent) as evidence:
        return hashlib.sha256(evidence.read(path.name)).hexdigest()


def live_gates():
    return [{"id": key, "command": command, "source": source,
             "status": "NOT_RUN", "evidence": []} for key, command, source in LIVE_GATES]


def plan(repo, output):
    work = output / "work"
    source = work / "source"
    consumer = work / "consumer"

    def step(key, cwd, argv, artifacts=()):
        return {"id": key, "cwd": str(cwd), "command": ["nice", "-n", "10", *argv],
                "required_artifacts": list(artifacts), "status": "NOT_RUN", "exit_code": None}

    def test(key, *packages):
        # ^Test excludes both fuzz seed execution and fuzz campaigns.
        return step(key, source, ["go", "test", "-p", "2", "-count=1", "-v",
                                  "-run", "^Test", *packages])

    return [
        step("source-sha", repo, ["git", "rev-parse", "HEAD"]),
        step("source-clean", repo, ["git", "status", "--porcelain", "--untracked-files=all"]),
        step("source-archive", repo, ["git", "archive", "--format=tar", "-o",
                                      str(output / "source.tar"), "HEAD"], ["source.tar"]),
        step("toolchain", source, ["go", "version"]),
        step("go-environment", source, ["go", "env", "-json", "GOOS", "GOARCH", "GOVERSION",
                                        "GOTOOLCHAIN", "GOMODCACHE", "GOPROXY", "GOSUMDB", "CGO_ENABLED"]),
        step("receipt-tests", source, ["python3", "-B", "-m", "unittest", "discover",
                                        "-s", "test/offline", "-p", "test_*.py", "-v"]),
        test("unit", ".", "./internal/uapi", "./internal/ctrl", "./internal/queue", "./internal/logging"),
        test("ram", "./examples/ublk-mem"),
        test("snapshots", "./examples/ublk-snapshot"),
        test("ordinary-file", "./examples/ublk-loop"),
        step("consumer", consumer, ["go", "run", "-p", "2", "-mod=mod", "."]),
        step("snapshot-demo", source, ["go", "run", "-p", "2", "./examples/ublk-snapshot", "-out",
                                       str(output / "snapshots")], ["snapshots/receipt.json", "snapshots/diff.html"]),
        step("compression-demo", source, ["go", "run", "-p", "2", "./examples/ublk-mem", "--demo",
                                          "--demo-dir=" + str(output / "compression")],
             ["compression/report.json", "compression/index.html"]),
    ]


class Interrupted(Exception):
    def __init__(self, message, exit_code=None):
        super().__init__(message)
        self.exit_code = exit_code


class CleanupError(RuntimeError):
    """The owned process group could not be confirmed stopped."""

    def __init__(self, message, exit_code=None, interruption=None):
        super().__init__(message)
        self.exit_code = exit_code
        self.interruption = interruption


def group_alive(pgid):
    # Linux /proc distinguishes unreaped zombies from processes that can run.
    # Grandchildren may be reparented to an init that does not promptly reap.
    for entry in Path("/proc").iterdir():
        if not entry.name.isdecimal():
            continue
        try:
            fields = (entry / "stat").read_text().rsplit(")", 1)[1].split()
            if int(fields[2]) == pgid and fields[0] not in ("Z", "X"):
                return True
        except (FileNotFoundError, ProcessLookupError):
            continue
    return False


def stop_group(child, grace=5, escalation=5):
    def send(signum):
        try:
            os.killpg(child.pid, signum)
        except ProcessLookupError:
            pass  # The child/group may have exited since the last observation.

    inspection_error = None

    def stopped_before(deadline):
        nonlocal inspection_error
        while True:
            child.poll()  # Reap the directly launched child, even if it exited first.
            try:
                empty = not group_alive(child.pid)
            except Exception as error:
                # Inability to inspect is never proof of emptiness. Still give
                # TERM/KILL their bounded attempts and reap the direct child.
                inspection_error = error
                empty = False
            if child.returncode is not None and empty:
                return True
            if time.monotonic() >= deadline:
                return False
            time.sleep(0.02)

    send(signal.SIGTERM)
    if stopped_before(time.monotonic() + grace):
        child.wait()
        return
    send(signal.SIGKILL)
    if not stopped_before(time.monotonic() + escalation):
        detail = f": {inspection_error}" if inspection_error else ""
        raise CleanupError("owned process group cleanup unconfirmed" + detail)
    child.wait()


def process(argv, cwd, env, log):
    # Keep ownership from launch through reaping and group verification. Signals
    # during cleanup are latched so neither TERM nor KILL waits can be escaped.
    launching, cleaning = True, False
    pending_signal = None
    exit_code = None

    def interrupt(signum, frame):
        nonlocal pending_signal
        if pending_signal is None:
            pending_signal = signum
            if not launching and not cleaning:
                raise Interrupted(f"signal {signum}")

    previous = {sig: signal.getsignal(sig) for sig in (signal.SIGTERM, signal.SIGINT)}
    child = None
    cleanup_attempted = False
    completed = False
    try:
        for sig in previous:
            signal.signal(sig, interrupt)
        child = subprocess.Popen(argv, cwd=cwd, env=env, stdout=log,
                                 stderr=subprocess.STDOUT, start_new_session=True)
        launching = False
        if pending_signal is not None:
            raise Interrupted(f"signal {pending_signal}")
        exit_code = child.wait()
        cleaning = True
        # A successful leader says nothing about descendants in its session.
        if group_alive(child.pid):
            cleanup_attempted = True
            stop_group(child)
        if pending_signal is not None:
            raise Interrupted(f"signal {pending_signal}", exit_code=exit_code)
        completed = True
        return exit_code
    except BaseException as original:
        cleaning = True
        # wait() can reap the child before a signal interrupts its assignment.
        # Snapshot that observation before cleanup can terminate a running child.
        if child is not None and exit_code is None:
            exit_code = child.returncode
        if isinstance(original, (Interrupted, KeyboardInterrupt)) and getattr(original, "exit_code", None) is None:
            original.exit_code = exit_code
        if child is not None and not cleanup_attempted:
            cleanup_attempted = True
            try:
                stop_group(child)
            except Exception as error:
                interruption = (f"signal {pending_signal}" if pending_signal is not None else
                                str(original) if isinstance(original, (Interrupted, KeyboardInterrupt)) else None)
                raise CleanupError(f"process group cleanup failed: {error}",
                                   exit_code=exit_code, interruption=interruption) from error
        if not isinstance(original, (Interrupted, KeyboardInterrupt)):
            # Includes inspection errors and failures during normal-exit cleanup.
            raise CleanupError(f"process group cleanup failed: {original}", exit_code=exit_code,
                               interruption=f"signal {pending_signal}" if pending_signal else None) from original
        raise
    finally:
        for sig, handler in previous.items():
            signal.signal(sig, handler)
        if completed and pending_signal is not None:
            raise Interrupted(f"signal {pending_signal}", exit_code=exit_code)


class Acceptance:
    def __init__(self, repo, output, runner=process):
        uid = os.geteuid()
        if type(uid) is not int or uid <= 0:
            raise ValueError("offline acceptance requires a non-root UID")
        self.repo, self.output, self.runner = repo, output, runner
        self._recorded_bytes = {}
        self.evidence = Evidence(output, create=True)
        try:
            self.evidence.__enter__()
            self.evidence.mkdir("logs")
            self.evidence.mkdir("work")
            self.evidence.mkdir("work/tmp")
        except BaseException:
            self.evidence.close()
            raise
        # Network is disabled for Go. Cache locations are inherited so cached
        # dependencies suffice; temporary files and test fixtures stay local.
        self.env = {**os.environ, "TMPDIR": str(output / "work" / "tmp"),
                    "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local",
                    "GOWORK": "off", "GOENV": "off", "GOFLAGS": "", "CGO_ENABLED": "0",
                    "GOTELEMETRY": "off", "PYTHONDONTWRITEBYTECODE": "1"}
        self.receipt = {"version": 1, "kind": "go-ublk-offline-acceptance", "started_at": now(),
                        "output": str(output), "repo": str(repo), "source_sha": None,
                        "python": platform.python_version(), "uid": uid,
                        "offline_status": "RUNNING", "release_status": "OUTSTANDING",
                        "release_complete": False, "live_gates": live_gates(),
                        "release_contract": "site/content/go-ublk/releases.md",
                        "live_evidence_attachment_fields": ["source_sha", "gate_id", "command",
                            "exit_code", "kernel", "architecture", "ublk_srcversion", "environment",
                            "test_results", "skips", "log_paths", "log_sha256"],
                        "claims": {"physical_power_loss": False, "throughput": False,
                                   "done_done": False}, "cleanup": "PENDING", "artifacts": {},
                        "steps": plan(repo, output)}
        try:
            self.save()
        except BaseException:
            self.evidence.close()
            raise

    def save(self):
        # Atomic replacement leaves RUNNING on abrupt death, never a partial PASS.
        self.evidence.publish((json.dumps(self.receipt, indent=2) + "\n").encode("utf-8"))

    def after_step(self, step):
        log = self._recorded_bytes[step["log"]].decode("utf-8")
        if step["id"] == "source-sha":
            sha = log.strip()
            if not re.fullmatch(r"[0-9a-f]{40}", sha):
                raise ValueError("invalid source SHA")
            self.receipt["source_sha"] = sha
            self.receipt["steps"][2]["command"][-1] = sha
        elif step["id"] == "source-clean" and log.strip():
            raise ValueError("commit all source changes before acceptance; use an output outside the checkout")
        elif step["id"] == "source-archive":
            source = self.output / "work" / "source"
            source.mkdir()
            with tarfile.open(fileobj=io.BytesIO(self._recorded_bytes["source.tar"])) as archive:
                archive.extractall(source, filter="data")
            consumer = self.output / "work" / "consumer"
            consumer.mkdir()
            shutil.copyfile(source / "test/offline/consumer/main.go", consumer / "main.go")
            shutil.copyfile(source / "go.sum", consumer / "go.sum")
            (consumer / "go.mod").write_text(
                "module offline-consumer\n\ngo 1.25\n\n"
                "require github.com/ehrlich-b/go-ublk v0.0.0\n\n"
                f"replace github.com/ehrlich-b/go-ublk => {json.dumps(str(source))}\n")
            # Keep the exact fresh-consumer inputs after workspace cleanup.
            self.evidence.mkdir("consumer-inputs")
            for name in ("main.go", "go.mod", "go.sum"):
                relative = "consumer-inputs/" + name
                data = self.evidence.write(relative, (consumer / name).read_bytes())
                self.receipt["artifacts"][relative] = hashlib.sha256(data).hexdigest()
                self._recorded_bytes[relative] = data
        elif step["id"] == "toolchain":
            self.receipt["go_version"] = log.strip()
        elif step["id"] == "go-environment":
            self.receipt["go_environment"] = json.loads(log)
        elif step["id"] == "snapshot-demo":
            snapshot = json.loads(self._recorded_bytes["snapshots/receipt.json"])
            expected = [[7, 8, 128, 2048], [1024, 1025, 2048], [7, 8, 128, 1024, 1025, 2048]]
            actual = [[b["index"] for b in c["blocks"]] for c in snapshot["comparisons"]]
            if actual != expected or snapshot["after_all_views_closed"]["live_views"] != 0:
                raise ValueError("snapshot demo diff or reclamation mismatch")
        elif step["id"] == "compression-demo":
            report = json.loads(self._recorded_bytes["compression/report.json"])
            if len(report["backends"]) != 2 or any(
                len(b["phases"]) != 6 or any(p["mismatches"] or p["verified_bytes"] <= 0
                                             for p in b["phases"]) for b in report["backends"]
            ):
                raise ValueError("compression demo verification mismatch")

    def record(self, relative):
        with Evidence(self.output) as evidence:
            data = evidence.read(relative)
        self.receipt["artifacts"][relative] = hashlib.sha256(data).hexdigest()
        self._recorded_bytes[relative] = data
        return data

    def run(self):
        # Outside process(), latch signals rather than throwing through scratch
        # removal or atomic publication. Checkpoints stop work between commands.
        pending = [None]

        def interrupt(signum, frame):
            if pending[0] is None:
                pending[0] = f"signal {signum}"

        previous = {sig: signal.getsignal(sig) for sig in (signal.SIGTERM, signal.SIGINT)}
        try:
            for sig in previous:
                signal.signal(sig, interrupt)
            return self._run(pending)
        finally:
            self.evidence.close()
            for sig, handler in previous.items():
                signal.signal(sig, handler)

    def _run(self, pending):
        def checkpoint():
            if pending[0] is not None:
                raise Interrupted(pending[0])

        def note_interruption(message):
            self.receipt.setdefault("interruption", message)
            if self.receipt["offline_status"] != "FAILED":
                self.receipt.update(offline_status="INTERRUPTED", error=self.receipt["interruption"])

        active = None
        group_cleanup_failed = False
        try:
            for step in self.receipt["steps"]:
                checkpoint()
                active = step
                self._recorded_bytes.clear()
                step.update(status="RUNNING", started_at=now(), log="logs/" + step["id"] + ".log")
                self.save()
                checkpoint()
                print(step["id"], flush=True)
                with self.evidence.create_file(step["log"]) as log:
                    step["exit_code"] = self.runner(step["command"], Path(step["cwd"]), self.env, log)
                checkpoint()
                self.record(step["log"])
                if step["exit_code"] != 0:
                    raise ValueError(f"{step['id']} exited {step['exit_code']}")
                for artifact in step["required_artifacts"]:
                    if not self.record(artifact):
                        raise ValueError(f"empty artifact: {artifact}")
                self.after_step(step)
                checkpoint()
                step.update(status="PASSED", finished_at=now())
                self.save()
            self.receipt["offline_status"] = "PASSED"
        except (Interrupted, KeyboardInterrupt) as error:
            note_interruption(str(error) or "interrupted")
            if active:
                active["status"] = "INTERRUPTED"
                if getattr(error, "exit_code", None) is not None:
                    active["exit_code"] = error.exit_code
        except Exception as error:
            group_cleanup_failed = isinstance(error, CleanupError)
            self.receipt.update(offline_status="FAILED", error=str(error))
            if group_cleanup_failed:
                self.receipt["cleanup_error"] = str(error)
                if error.interruption:
                    note_interruption(error.interruption)
                if active:
                    active["exit_code"] = error.exit_code
            if active:
                active["status"] = "FAILED"
        finally:
            # Signals remain latched throughout cleanup, verification and save.
            try:
                shutil.rmtree("work", dir_fd=self.evidence.directories[()])
                self.receipt["cleanup"] = "FAILED" if group_cleanup_failed else "PASSED"
            except OSError as error:
                self.receipt.update(cleanup="FAILED", offline_status="FAILED",
                                    error=str(error), cleanup_error=str(error))
            # Scratch is a separate child-work boundary and may now be gone.
            for key in list(self.evidence.directories):
                if key and key[0] == "work":
                    del self.evidence.directories[key]
            self.receipt["finished_at"] = now()
            # A signal can arrive inside save(), after its JSON snapshot. Publish
            # again if the first interruption was latched during that save.
            saved = False
            failures = 0
            while failures < 3:
                if pending[0] is not None:
                    note_interruption(pending[0])
                published_interruption = self.receipt.get("interruption")
                try:
                    self.save()
                except OSError as error:
                    self.receipt.update(offline_status="FAILED", error=str(error),
                                        publication_error=str(error))
                    failures += 1
                    continue
                if self.receipt["offline_status"] == "PASSED":
                    try:
                        verify(self.output)
                    except Exception as error:
                        self.receipt.update(offline_status="FAILED", error=str(error))
                        continue
                if pending[0] is not None and published_interruption is None:
                    continue
                saved = True
                break
            if not saved:
                # Persistent storage failure cannot promise a terminal record.
                print("terminal receipt publication failed; inspect the last persisted record",
                      file=sys.stderr)
        return 0 if saved and self.receipt["offline_status"] == "PASSED" else 1


def verify(output):
    try:
        with Evidence(output) as evidence:
            return verify_receipt(output, evidence)
    except (KeyError, TypeError, AttributeError) as error:
        raise ValueError("malformed offline evidence") from error


def verify_receipt(output, evidence):
    r = json.loads(evidence.read("handoff.json"))
    if (type(r) is not dict or type(r.get("version")) is not int or
            type(r.get("uid")) is not int or r["uid"] <= 0 or
            type(r.get("claims")) is not dict or
            set(r["claims"]) != {"physical_power_loss", "throughput", "done_done"} or
            any(value is not False for value in r["claims"].values()) or
            type(r.get("steps")) is not list or
            any(type(step) is not dict for step in r["steps"]) or
            type(r.get("artifacts")) is not dict or
            any(type(k) is not str or type(v) is not str for k, v in r["artifacts"].items()) or
            type(r.get("repo")) is not str or not r["repo"] or
            type(r.get("source_sha")) is not str or
            type(r.get("go_version")) is not str or
            type(r.get("go_environment")) is not dict):
        raise ValueError("malformed offline evidence or invalid UID/claims")
    if (r["version"] != 1 or r["kind"] != "go-ublk-offline-acceptance" or
            r["offline_status"] != "PASSED" or r["cleanup"] != "PASSED" or
            r["release_status"] != "OUTSTANDING" or r["release_complete"] is not False or
            r["live_gates"] != live_gates() or any(r["claims"].values()) or
            not re.fullmatch(r"[0-9a-f]{40}", r["source_sha"] or "") or
            not r["go_version"] or not r["go_environment"] or evidence.exists("work")):
        raise ValueError("incomplete offline evidence or invalid release claims")
    expected = plan(Path(r["repo"]), output)
    expected[2]["command"][-1] = r["source_sha"]
    if len(r["steps"]) != len(expected):
        raise ValueError("missing check")
    required = {"consumer-inputs/" + name for name in ("main.go", "go.mod", "go.sum")}
    for actual, want in zip(r["steps"], expected):
        for key in ("id", "command", "cwd", "required_artifacts"):
            if actual[key] != want[key]:
                raise ValueError(f"check definition changed: {want['id']}")
        if (actual["status"] != "PASSED" or type(actual["exit_code"]) is not int or
                actual["exit_code"] != 0):
            raise ValueError(f"check did not pass: {want['id']}")
        if actual["log"] != "logs/" + want["id"] + ".log":
            raise ValueError("invalid log path")
        required.update([actual["log"], *want["required_artifacts"]])
    if set(r["artifacts"]) != required:
        raise ValueError("missing artifact record")
    provenance = {}
    provenance_names = {"logs/source-sha.log", "logs/toolchain.log", "logs/go-environment.log"}
    for relative, sha in r["artifacts"].items():
        data = evidence.read(relative)
        if relative in provenance_names:
            provenance[relative] = data
        if hashlib.sha256(data).hexdigest() != sha:
            raise ValueError(f"artifact changed: {relative}")
    if (provenance["logs/source-sha.log"].decode("utf-8").strip() != r["source_sha"] or
            provenance["logs/toolchain.log"].decode("utf-8").strip() != r["go_version"] or
            json.loads(provenance["logs/go-environment.log"]) != r["go_environment"]):
        raise ValueError("provenance does not match command output")
    return r


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--output", type=Path, help="new evidence directory outside the checkout")
    group.add_argument("--verify", type=Path, help="verify a retained offline handoff and all artifacts")
    args = parser.parse_args()
    try:
        if args.verify:
            # Pin the spelling supplied by the caller before collapsing '..'.
            # Existing version-1 CLI receipts record canonical absolute paths.
            with Evidence(args.verify.absolute()) as evidence:
                verify_receipt(Path(os.path.abspath(args.verify)), evidence)
            print("Offline evidence verified; release gates remain outstanding.")
            return 0
        repo = Path(__file__).resolve().parents[1]
        output = args.output.absolute()
        # Validate existing ancestors before creating output; never erase links
        # by resolving them. The new output itself must not already exist.
        with Evidence(output.parent):
            pass
        output = Path(os.path.abspath(output))
        if output == repo or repo in output.parents:
            raise ValueError("output must be outside the checkout")
        if sys.version_info < (3, 12):
            raise ValueError("Python 3.12 or newer is required")
        def interrupt(signum, frame):
            raise Interrupted(f"signal {signum}")
        signal.signal(signal.SIGTERM, interrupt)
        signal.signal(signal.SIGINT, interrupt)
        session = Acceptance(repo, output)
        code = session.run()
        print(f"Offline {session.receipt['offline_status']}; release OUTSTANDING: {output / 'handoff.json'}")
        return code
    except Exception as error:
        print(error, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
