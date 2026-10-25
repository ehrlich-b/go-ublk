"""Controlled command outcomes: these tests never execute Go or kernel code."""

import contextlib
import io
import json
import os
import signal
from pathlib import Path
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "scripts"))
import offline_acceptance as acceptance


class FakeRunner:
    def __init__(self, fail=None, interrupt=None, missing=None):
        self.fail, self.interrupt, self.missing = fail, interrupt, missing
        self.commands = []

    def __call__(self, argv, cwd, env, log):
        key = Path(log.name).stem
        self.commands.append((key, argv, cwd, env))
        if key == self.interrupt:
            log.write(b"partial output\n")
            raise acceptance.Interrupted("controlled SIGTERM")
        if key == self.fail:
            log.write(b"controlled failure\n")
            return 23
        if key == "source-sha":
            log.write(b"a" * 40 + b"\n")
        elif key == "source-clean":
            pass
        elif key == "source-archive" and self.missing != "source.tar":
            with tarfile.open(argv[-2], "w") as archive:
                for name in ("test/offline/consumer/main.go", "go.sum"):
                    info = tarfile.TarInfo(name)
                    data = b"fake fixture\n"
                    info.size = len(data)
                    archive.addfile(info, io.BytesIO(data))
        elif key == "toolchain":
            log.write(b"go version fake linux/amd64\n")
        elif key == "go-environment":
            log.write(b'{"GOVERSION":"fake","GOPROXY":"off"}\n')
        elif key == "snapshot-demo":
            self.write(log, "snapshots/receipt.json", json.dumps({
                "comparisons": [{"blocks": [{"index": i} for i in blocks]} for blocks in
                                ([7, 8, 128, 2048], [1024, 1025, 2048], [7, 8, 128, 1024, 1025, 2048])],
                "after_all_views_closed": {"live_views": 0}}))
            self.write(log, "snapshots/diff.html", "<html>fake snapshot</html>")
        elif key == "compression-demo":
            self.write(log, "compression/report.json", json.dumps({"backends": [
                {"phases": [{"mismatches": 0, "verified_bytes": 100}] * 6}] * 2}))
            self.write(log, "compression/index.html", "<html>fake compression</html>")
        else:
            log.write(b"controlled success\n")
        return 0

    def write(self, log, name, content):
        if name != self.missing:
            dest = Path(log.name).parents[1] / name
            dest.parent.mkdir(exist_ok=True)
            dest.write_text(content)


class AcceptanceFixture(unittest.TestCase):
    def setUp(self):
        uid = patch.object(acceptance.os, "geteuid", return_value=1000)
        uid.start()
        self.addCleanup(uid.stop)
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.base = Path(self.temporary.name)
        self.repo, self.output = self.base / "repo", self.base / "evidence"
        self.repo.mkdir()

    def run_fake(self, **kwargs):
        fake = FakeRunner(**kwargs)
        session = acceptance.Acceptance(self.repo, self.output, runner=fake)
        with contextlib.redirect_stdout(io.StringIO()):
            result = session.run()
        return result, session.receipt, fake

    def assert_rejected(self):
        with self.assertRaises((ValueError, OSError, KeyError)):
            acceptance.verify(self.output)


class AcceptanceTests(AcceptanceFixture):
    def test_success_is_only_offline_and_binds_every_command(self):
        code, receipt, fake = self.run_fake()
        self.assertEqual(code, 0)
        self.assertEqual(receipt["uid"], 1000)
        self.assertEqual(acceptance.verify(self.output), receipt)
        self.assertEqual(receipt["source_sha"], "a" * 40)
        self.assertEqual(receipt["go_version"], "go version fake linux/amd64")
        self.assertFalse(receipt["release_complete"])
        self.assertEqual(receipt["release_status"], "OUTSTANDING")
        self.assertTrue(all(g["status"] == "NOT_RUN" and not g["evidence"] for g in receipt["live_gates"]))
        self.assertEqual(len(fake.commands), len(receipt["steps"]))
        self.assertFalse((self.output / "work").exists())
        for (key, argv, cwd, env), step in zip(fake.commands, receipt["steps"]):
            self.assertEqual(argv, step["command"])
            self.assertEqual(argv[:3], ["nice", "-n", "10"])
            self.assertEqual(step["exit_code"], 0)
            self.assertIn(step["log"], receipt["artifacts"])
            self.assertEqual(env["GOPROXY"], "off")
            self.assertEqual(env["GOWORK"], "off")
            if "test" in argv:
                self.assertIn("^Test", argv)
                self.assertEqual(argv[argv.index("-p") + 1], "2")

    def test_nonzero_command_fails_and_later_cells_are_not_run(self):
        code, r, _ = self.run_fake(fail="unit")
        self.assertEqual(code, 1)
        failed = next(s for s in r["steps"] if s["id"] == "unit")
        self.assertEqual((failed["status"], failed["exit_code"]), ("FAILED", 23))
        self.assertTrue(all(s["status"] == "NOT_RUN" and s["exit_code"] is None for s in r["steps"][7:]))
        self.assert_rejected()

    def test_interrupted_runner_never_passes(self):
        code, r, _ = self.run_fake(interrupt="snapshots")
        self.assertEqual(code, 1)
        self.assertEqual(r["offline_status"], "INTERRUPTED")
        self.assertEqual(r["cleanup"], "PASSED")
        self.assert_rejected()

    def test_abrupt_death_leaves_running_receipt(self):
        session = acceptance.Acceptance(self.repo, self.output)
        # This is the on-disk state before the first command (also safe after SIGKILL).
        self.assertEqual(session.receipt["offline_status"], "RUNNING")
        self.assert_rejected()

    def test_zero_exit_missing_demo_artifact_cannot_pass(self):
        code, r, _ = self.run_fake(missing="snapshots/diff.html")
        self.assertEqual(code, 1)
        self.assertEqual(r["offline_status"], "FAILED")
        self.assertIn("missing regular artifact", r["error"])
        self.assert_rejected()

    def test_zero_exit_missing_archive_cannot_pass(self):
        code, r, _ = self.run_fake(missing="source.tar")
        self.assertEqual(code, 1)
        self.assertEqual(r["offline_status"], "FAILED")
        self.assert_rejected()

    def test_deleted_log_invalidates_previously_passed_receipt(self):
        self.run_fake()
        (self.output / "logs/unit.log").unlink()
        self.assert_rejected()

    def test_changed_artifact_invalidates_previously_passed_receipt(self):
        self.run_fake()
        (self.output / "snapshots/receipt.json").write_text("{}")
        self.assert_rejected()

    def test_missing_artifact_hash_is_not_ignored(self):
        _, r, _ = self.run_fake()
        del r["artifacts"]["snapshots/diff.html"]
        (self.output / "handoff.json").write_text(json.dumps(r))
        self.assert_rejected()

    def test_missing_check_is_not_ignored(self):
        _, r, _ = self.run_fake()
        r["steps"].pop()
        (self.output / "handoff.json").write_text(json.dumps(r))
        self.assert_rejected()

    def test_cannot_mark_release_or_live_cells_passed(self):
        _, r, _ = self.run_fake()
        r["release_complete"] = True
        r["release_status"] = "PASS"
        r["live_gates"][1]["status"] = "PASSED"
        (self.output / "handoff.json").write_text(json.dumps(r))
        self.assert_rejected()

    def test_cleanup_failure_prevents_pass(self):
        with patch.object(acceptance.shutil, "rmtree", side_effect=OSError("controlled cleanup failure")):
            code, r, _ = self.run_fake()
        self.assertEqual(code, 1)
        self.assertEqual(r["cleanup"], "FAILED")
        self.assert_rejected()

    def test_existing_output_refused_without_touching_evidence(self):
        self.output.mkdir()
        sentinel = self.output / "sentinel"
        sentinel.write_text("preserve")
        with self.assertRaises(FileExistsError):
            acceptance.Acceptance(self.repo, self.output)
        self.assertEqual(sentinel.read_text(), "preserve")

    def test_dirty_source_is_rejected(self):
        fake = FakeRunner()
        def dirty(argv, cwd, env, log):
            if Path(log.name).stem == "source-clean":
                log.write(b" M backend.go\n")
                return 0
            return fake(argv, cwd, env, log)
        session = acceptance.Acceptance(self.repo, self.output, runner=dirty)
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(session.run(), 1)
        self.assertIn("commit all source changes", session.receipt["error"])
        self.assert_rejected()

    def test_process_cleanup_failure_cannot_be_marked_clean(self):
        def failed_group(argv, cwd, env, log):
            raise acceptance.CleanupError("controlled surviving group")
        session = acceptance.Acceptance(self.repo, self.output, runner=failed_group)
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(session.run(), 1)
        self.assertEqual(session.receipt["cleanup"], "FAILED")
        self.assertEqual(session.receipt["offline_status"], "FAILED")
        self.assert_rejected()

    def test_original_live_contract_remains_outstanding(self):
        gates = {g["id"]: g for g in acceptance.live_gates()}
        required = {"release-check", "kernel-matrix", "kernel-integration", "large-io", "guest-unit",
                    "e2e", "simple-e2e", "integrity-sweep", "example-backends", "teardown-churn",
                    "crash-consistency", "guest-powerfail", "shutdown-storm", "systemd-recovery-soak",
                    "stress", "performance", "vm-fuzz", "host-power-cut", "extended-soak-pressure",
                    "unprivileged-e2e", "recovery-mode-coverage", "tag-ci-publication"}
        self.assertEqual(set(gates), required)
        root = Path(__file__).resolve().parents[2]
        for gate in gates.values():
            self.assertEqual(gate["status"], "NOT_RUN")
            self.assertEqual(gate["evidence"], [])
            self.assertTrue((root / gate["source"]).is_file(), gate["source"])


class FinalizationTests(AcceptanceFixture):
    def setUp(self):
        super().setUp()
        evidence = os.environ.get("OFFLINE_TEST_EVIDENCE")
        if evidence:
            Path(evidence).mkdir(parents=True, exist_ok=True)
            self.base = Path(tempfile.mkdtemp(prefix=self._testMethodName + "-", dir=evidence))
            self.repo, self.output = self.base / "repo", self.base / "receipt"
            self.repo.mkdir()
        self.previous = {sig: signal.getsignal(sig) for sig in (signal.SIGTERM, signal.SIGINT)}

    def signals(self):
        # Self-signals are delivered synchronously by Python at each os.kill.
        for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGTERM, signal.SIGINT):
            os.kill(os.getpid(), sig)

    def assert_terminal(self, session, status="INTERRUPTED", cleanup="PASSED"):
        receipt = json.loads((self.output / "handoff.json").read_text())
        self.assertEqual(receipt, session.receipt)
        self.assertEqual(receipt["offline_status"], status)
        self.assertEqual(receipt["cleanup"], cleanup)
        self.assertEqual(receipt["interruption"], f"signal {signal.SIGTERM}")
        self.assertFalse(receipt["release_complete"])
        self.assertTrue(all(g["status"] == "NOT_RUN" for g in receipt["live_gates"]))
        self.assertEqual(self.previous, {sig: signal.getsignal(sig) for sig in self.previous})
        self.assert_rejected()

    def test_signals_after_last_process_completion(self):
        session = acceptance.Acceptance(self.repo, self.output, runner=FakeRunner())
        after_step = session.after_step
        def inject(step):
            after_step(step)
            if step["id"] == "compression-demo":
                self.signals()
        with patch.object(session, "after_step", side_effect=inject):
            self.assertEqual(session.run(), 1)
        self.assertEqual(session.receipt["steps"][-1]["exit_code"], 0)
        self.assert_terminal(session)

    def test_repeated_signals_during_scratch_cleanup(self):
        session = acceptance.Acceptance(self.repo, self.output, runner=FakeRunner())
        remove = acceptance.shutil.rmtree
        def inject(path, **kwargs):
            self.signals()
            remove(path, **kwargs)
        with patch.object(acceptance.shutil, "rmtree", side_effect=inject):
            self.assertEqual(session.run(), 1)
        self.assert_terminal(session)

    def test_signals_after_serialization_before_receipt_replace(self):
        session = acceptance.Acceptance(self.repo, self.output, runner=FakeRunner())
        replace = acceptance.os.replace
        injected = False
        def inject(path, target, **kwargs):
            nonlocal injected
            if "finished_at" in session.receipt and not injected:
                injected = True
                self.signals()
            return replace(path, target, **kwargs)
        with patch.object(acceptance.os, "replace", new=inject):
            self.assertEqual(session.run(), 1)
        self.assertTrue(injected)
        self.assert_terminal(session)

    def test_signals_after_receipt_replace(self):
        session = acceptance.Acceptance(self.repo, self.output, runner=FakeRunner())
        save = session.save
        injected = False
        def inject():
            nonlocal injected
            save()
            if "finished_at" in session.receipt and not injected:
                injected = True
                self.signals()
        with patch.object(session, "save", side_effect=inject):
            self.assertEqual(session.run(), 1)
        self.assert_terminal(session)

    def test_signals_during_real_verification(self):
        session = acceptance.Acceptance(self.repo, self.output, runner=FakeRunner())
        verify = acceptance.verify
        def inject(output):
            result = verify(output)
            self.signals()
            return result
        with patch.object(acceptance, "verify", side_effect=inject):
            self.assertEqual(session.run(), 1)
        self.assert_terminal(session)

    def test_failed_final_save_retries_with_failure_and_interruption(self):
        session = acceptance.Acceptance(self.repo, self.output, runner=FakeRunner())
        replace = acceptance.os.replace
        injected = False
        def inject(path, target, **kwargs):
            nonlocal injected
            if "finished_at" in session.receipt and not injected:
                injected = True
                self.signals()
                raise OSError("controlled final save failure")
            return replace(path, target, **kwargs)
        with patch.object(acceptance.os, "replace", new=inject):
            self.assertEqual(session.run(), 1)
        self.assert_terminal(session, status="FAILED")
        self.assertEqual(session.receipt["publication_error"], "controlled final save failure")

    def test_permanent_save_failure_keeps_last_record_unverifiable(self):
        session = acceptance.Acceptance(self.repo, self.output, runner=FakeRunner())
        save = session.save
        failures = []
        def inject():
            if "finished_at" in session.receipt:
                failures.append(1)
                self.signals()
                raise OSError("storage unavailable")
            save()
        with patch.object(session, "save", side_effect=inject), contextlib.redirect_stderr(io.StringIO()) as log:
            self.assertEqual(session.run(), 1)
        self.assertEqual(len(failures), 3)
        self.assertIn("inspect the last persisted record", log.getvalue())
        self.assertEqual(session.receipt["offline_status"], "FAILED")
        self.assertEqual(session.receipt["publication_error"], "storage unavailable")
        self.assertEqual(json.loads((self.output / "handoff.json").read_text())["offline_status"], "RUNNING")
        self.assert_rejected()
        self.assertEqual(self.previous, {sig: signal.getsignal(sig) for sig in self.previous})

    def test_original_interruption_survives_scratch_cleanup_failure(self):
        session = acceptance.Acceptance(self.repo, self.output, runner=FakeRunner(interrupt="unit"))
        with patch.object(acceptance.shutil, "rmtree", side_effect=OSError("scratch still present")):
            self.assertEqual(session.run(), 1)
        r = json.loads((self.output / "handoff.json").read_text())
        self.assertEqual(r["offline_status"], "FAILED")
        self.assertEqual(r["cleanup"], "FAILED")
        self.assertEqual(r["interruption"], "controlled SIGTERM")
        self.assertEqual(r["cleanup_error"], "scratch still present")
        self.assert_rejected()

    def test_original_interruption_survives_group_cleanup_failure(self):
        def failed_group(argv, cwd, env, log):
            raise acceptance.CleanupError("group unconfirmed", exit_code=23, interruption="signal 15")
        session = acceptance.Acceptance(self.repo, self.output, runner=failed_group)
        self.assertEqual(session.run(), 1)
        self.assert_terminal(session, status="FAILED", cleanup="FAILED")
        self.assertEqual(session.receipt["steps"][0]["exit_code"], 23)
        self.assertEqual(session.receipt["cleanup_error"], "group unconfirmed")


if __name__ == "__main__":
    unittest.main()
