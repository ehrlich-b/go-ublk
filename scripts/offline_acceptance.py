#!/usr/bin/env python3
"""Device-free source acceptance, never a release approval. Python 3.12+."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import signal
import subprocess
import sys
import tarfile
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


def digest(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError(f"missing regular artifact: {path}")
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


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
    pass


def process(argv, cwd, env, log):
    # A private group lets SIGTERM/INT terminate go and its children as well.
    with subprocess.Popen(argv, cwd=cwd, env=env, stdout=log, stderr=subprocess.STDOUT,
                          start_new_session=True) as child:
        try:
            return child.wait()
        except BaseException:
            os.killpg(child.pid, signal.SIGTERM)
            try:
                child.wait(timeout=5)
            except subprocess.TimeoutExpired:
                os.killpg(child.pid, signal.SIGKILL)
                child.wait()
            raise


class Acceptance:
    def __init__(self, repo, output, runner=process):
        self.repo, self.output, self.runner = repo, output, runner
        output.mkdir(parents=True, exist_ok=False)
        (output / "logs").mkdir()
        (output / "work" / "tmp").mkdir(parents=True)
        # Network is disabled for Go. Cache locations are inherited so cached
        # dependencies suffice; temporary files and test fixtures stay local.
        self.env = {**os.environ, "TMPDIR": str(output / "work" / "tmp"),
                    "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local",
                    "GOWORK": "off", "GOENV": "off", "GOFLAGS": "", "CGO_ENABLED": "0",
                    "GOTELEMETRY": "off", "PYTHONDONTWRITEBYTECODE": "1"}
        self.receipt = {"version": 1, "kind": "go-ublk-offline-acceptance", "started_at": now(),
                        "output": str(output), "repo": str(repo), "source_sha": None,
                        "python": platform.python_version(), "uid": os.geteuid(),
                        "offline_status": "RUNNING", "release_status": "OUTSTANDING",
                        "release_complete": False, "live_gates": live_gates(),
                        "release_contract": "site/content/go-ublk/releases.md",
                        "live_evidence_attachment_fields": ["source_sha", "gate_id", "command",
                            "exit_code", "kernel", "architecture", "ublk_srcversion", "environment",
                            "test_results", "skips", "log_paths", "log_sha256"],
                        "claims": {"physical_power_loss": False, "throughput": False,
                                   "done_done": False}, "cleanup": "PENDING", "artifacts": {},
                        "steps": plan(repo, output)}
        self.save()

    def save(self):
        # Atomic replacement leaves RUNNING on abrupt death, never a partial PASS.
        target = self.output / "handoff.json"
        temporary = self.output / "handoff.json.tmp"
        temporary.write_text(json.dumps(self.receipt, indent=2) + "\n")
        temporary.replace(target)

    def after_step(self, step):
        log = (self.output / step["log"]).read_text()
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
            with tarfile.open(self.output / "source.tar") as archive:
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
            for name in ("main.go", "go.mod", "go.sum"):
                dest = self.output / "consumer-inputs" / name
                dest.parent.mkdir(exist_ok=True)
                shutil.copyfile(consumer / name, dest)
                self.record(str(dest.relative_to(self.output)))
        elif step["id"] == "toolchain":
            self.receipt["go_version"] = log.strip()
        elif step["id"] == "go-environment":
            self.receipt["go_environment"] = json.loads(log)
        elif step["id"] == "snapshot-demo":
            snapshot = json.loads((self.output / "snapshots/receipt.json").read_text())
            expected = [[7, 8, 128, 2048], [1024, 1025, 2048], [7, 8, 128, 1024, 1025, 2048]]
            actual = [[b["index"] for b in c["blocks"]] for c in snapshot["comparisons"]]
            if actual != expected or snapshot["after_all_views_closed"]["live_views"] != 0:
                raise ValueError("snapshot demo diff or reclamation mismatch")
        elif step["id"] == "compression-demo":
            report = json.loads((self.output / "compression/report.json").read_text())
            if len(report["backends"]) != 2 or any(
                len(b["phases"]) != 6 or any(p["mismatches"] or p["verified_bytes"] <= 0
                                             for p in b["phases"]) for b in report["backends"]
            ):
                raise ValueError("compression demo verification mismatch")

    def record(self, relative):
        self.receipt["artifacts"][relative] = digest(self.output / relative)

    def run(self):
        active = None
        try:
            for step in self.receipt["steps"]:
                active = step
                step.update(status="RUNNING", started_at=now(), log="logs/" + step["id"] + ".log")
                self.save()
                print(step["id"], flush=True)
                with (self.output / step["log"]).open("wb") as log:
                    step["exit_code"] = self.runner(step["command"], Path(step["cwd"]), self.env, log)
                self.record(step["log"])
                if step["exit_code"] != 0:
                    raise ValueError(f"{step['id']} exited {step['exit_code']}")
                for artifact in step["required_artifacts"]:
                    self.record(artifact)
                    if (self.output / artifact).stat().st_size == 0:
                        raise ValueError(f"empty artifact: {artifact}")
                self.after_step(step)
                step.update(status="PASSED", finished_at=now())
                self.save()
            self.receipt["offline_status"] = "PASSED"
        except (Interrupted, KeyboardInterrupt) as error:
            self.receipt.update(offline_status="INTERRUPTED", error=str(error) or "interrupted")
            if active:
                active["status"] = "INTERRUPTED"
        except Exception as error:
            self.receipt.update(offline_status="FAILED", error=str(error))
            if active:
                active["status"] = "FAILED"
        finally:
            # Only our newly created scratch workspace is removed. Evidence stays.
            try:
                shutil.rmtree(self.output / "work")
                self.receipt["cleanup"] = "PASSED"
            except OSError as error:
                self.receipt.update(cleanup="FAILED", offline_status="FAILED", error=str(error))
            self.receipt["finished_at"] = now()
            self.save()
        if self.receipt["offline_status"] == "PASSED":
            try:
                verify(self.output)
            except Exception as error:
                self.receipt.update(offline_status="FAILED", error=str(error))
                self.save()
        return 0 if self.receipt["offline_status"] == "PASSED" else 1


def verify(output):
    r = json.loads((output / "handoff.json").read_text())
    if (r["version"] != 1 or r["kind"] != "go-ublk-offline-acceptance" or
            r["offline_status"] != "PASSED" or r["cleanup"] != "PASSED" or
            r["release_status"] != "OUTSTANDING" or r["release_complete"] is not False or
            r["live_gates"] != live_gates() or any(r["claims"].values()) or
            not re.fullmatch(r"[0-9a-f]{40}", r["source_sha"] or "") or
            not r["go_version"] or not r["go_environment"] or (output / "work").exists()):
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
        if actual["status"] != "PASSED" or actual["exit_code"] != 0:
            raise ValueError(f"check did not pass: {want['id']}")
        if actual["log"] != "logs/" + want["id"] + ".log":
            raise ValueError("invalid log path")
        required.update([actual["log"], *want["required_artifacts"]])
    if set(r["artifacts"]) != required:
        raise ValueError("missing artifact record")
    for relative, sha in r["artifacts"].items():
        if digest(output / relative) != sha:
            raise ValueError(f"artifact changed: {relative}")
    if ((output / "logs/source-sha.log").read_text().strip() != r["source_sha"] or
            (output / "logs/toolchain.log").read_text().strip() != r["go_version"] or
            json.loads((output / "logs/go-environment.log").read_text()) != r["go_environment"]):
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
            verify(args.verify.resolve())
            print("Offline evidence verified; release gates remain outstanding.")
            return 0
        repo = Path(__file__).resolve().parents[1]
        output = args.output.resolve()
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
