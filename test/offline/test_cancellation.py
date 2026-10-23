"""Bounded cancellation of private real process groups, without Go or devices."""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

from test_acceptance import acceptance
from process_fixture import wait_for


def living(pid):
    try:
        return Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()[0] not in ("Z", "X")
    except FileNotFoundError:
        return False


class CancellationTests(unittest.TestCase):
    def exercise(self, mode, repeated=False):
        # If requested, retain subprocess exits/receipts outside the source tree.
        evidence = os.environ.get("OFFLINE_TEST_EVIDENCE")
        if evidence:
            Path(evidence).mkdir(parents=True, exist_ok=True)
            base = Path(tempfile.mkdtemp(prefix=mode + "-", dir=evidence))
        else:
            temporary = tempfile.TemporaryDirectory(prefix="offline-process-")
            self.addCleanup(temporary.cleanup)
            base = Path(temporary.name)
        sentinel = subprocess.Popen([sys.executable, "-B", "-c", "import time; time.sleep(60)"],
                                    start_new_session=True)
        harness = None
        started = time.monotonic()
        try:
            if repeated:
                (base / "hold-escalation").touch()
            with (base / "harness.log").open("wb") as log:
                harness = subprocess.Popen([sys.executable, "-B", str(Path(__file__).with_name("process_fixture.py")),
                                            "harness", str(base), mode, acceptance.__file__],
                                           stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
                wait_for(base / "leader-pid", 5)
                wait_for(base / "descendant-pid", 5)
                leader = int((base / "leader-pid").read_text())
                descendant = int((base / "descendant-pid").read_text())
                os.kill(harness.pid, signal.SIGTERM)
                # The child handler acknowledges TERM only after cancellation begins.
                wait_for(base / "leader-term", 5)
                if repeated:
                    for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGTERM):
                        os.kill(harness.pid, sig)
                        time.sleep(0.03)
                    wait_for(base / "escalation", 7)
                    for sig in (signal.SIGINT, signal.SIGTERM):
                        os.kill(harness.pid, sig)
                        time.sleep(0.03)
                    (base / "release-escalation").touch()
                code = harness.wait(timeout=12)
            receipt = json.loads((base / "receipt/handoff.json").read_text())
            result = {"exit": code, "receipt": receipt["offline_status"], "cleanup": receipt["cleanup"],
                      "leader_alive": living(leader), "descendant_alive": living(descendant),
                      "sentinel_alive": sentinel.poll() is None, "seconds": time.monotonic() - started}
            (base / "result.json").write_text(json.dumps(result, indent=2) + "\n")
            self.assertEqual(code, 1, result)
            self.assertEqual(receipt["offline_status"], "INTERRUPTED", result)
            self.assertEqual(receipt["error"], f"signal {signal.SIGTERM}")
            self.assertEqual(receipt["cleanup"], "PASSED", result)
            self.assertFalse(result["leader_alive"], result)
            self.assertFalse(result["descendant_alive"], result)
            self.assertTrue(result["sentinel_alive"], result)
            self.assertTrue(json.loads((base / "reaping.json").read_text())["already_reaped"])
            self.assertLess(result["seconds"], 15)
            self.assertTrue(all(s["status"] == "NOT_RUN" for s in receipt["steps"][7:]))
            with self.assertRaises(ValueError):
                acceptance.verify(base / "receipt")
        finally:
            state = {"harness_exit_before_cleanup": harness.poll() if harness else None}
            for role in ("leader", "descendant"):
                path = base / (role + "-pid")
                if path.exists():
                    state[role + "_alive_before_cleanup"] = living(int(path.read_text()))
            state["sentinel_alive_before_cleanup"] = sentinel.poll() is None
            (base / "finally-state.json").write_text(json.dumps(state, indent=2) + "\n")
            # Kill only groups launched by this test; never signal a shared group.
            leader_file = base / "leader-pid"
            if leader_file.exists():
                try:
                    os.killpg(int(leader_file.read_text()), signal.SIGKILL)
                except ProcessLookupError:
                    pass
            if harness is not None:
                if harness.poll() is None:
                    harness.kill()
                harness.wait(timeout=5)
            sentinel.terminate()
            sentinel.wait(timeout=5)

    def test_repeated_signals_during_grace_and_escalation(self):
        self.exercise("ignore", repeated=True)

    def test_term_ignoring_child_is_killed(self):
        self.exercise("ignore")

    def test_child_exits_during_cancellation(self):
        self.exercise("exit")

    def test_exited_leader_does_not_hide_descendant(self):
        self.exercise("leader-exits")

    def test_exit_between_signal_and_kill_preserves_interruption(self):
        # Deterministic ESRCH at the exact race; real exit is covered above.
        child = unittest.mock.Mock(pid=987654, returncode=0)
        with patch.object(acceptance.os, "killpg", side_effect=ProcessLookupError), \
                patch.object(acceptance, "group_alive", return_value=False):
            acceptance.stop_group(child, grace=0, escalation=0)
        child.wait.assert_called_once()

    def test_unconfirmed_group_never_reports_cleanup_success(self):
        child = unittest.mock.Mock(pid=987654, returncode=0)
        with patch.object(acceptance.os, "killpg"), \
                patch.object(acceptance, "group_alive", return_value=True):
            with self.assertRaises(acceptance.CleanupError):
                acceptance.stop_group(child, grace=0, escalation=0)

    def test_launch_window_signal_retains_handle_and_restores_handlers(self):
        child = unittest.mock.Mock()
        previous = {sig: signal.getsignal(sig) for sig in (signal.SIGTERM, signal.SIGINT)}

        def launch(*args, **kwargs):
            signal.getsignal(signal.SIGTERM)(signal.SIGTERM, None)
            signal.getsignal(signal.SIGINT)(signal.SIGINT, None)
            return child

        with patch.object(acceptance.subprocess, "Popen", side_effect=launch), \
                patch.object(acceptance, "stop_group") as stop:
            with self.assertRaisesRegex(acceptance.Interrupted, f"signal {signal.SIGTERM}"):
                acceptance.process(["unused"], Path.cwd(), {}, None)
            stop.assert_called_once_with(child)
        self.assertEqual(previous, {sig: signal.getsignal(sig) for sig in previous})

    def test_cleanup_error_is_explicit_and_handlers_are_restored(self):
        child = unittest.mock.Mock()
        child.wait.side_effect = acceptance.Interrupted("first signal")
        previous = {sig: signal.getsignal(sig) for sig in (signal.SIGTERM, signal.SIGINT)}
        with patch.object(acceptance.subprocess, "Popen", return_value=child), \
                patch.object(acceptance, "stop_group", side_effect=PermissionError("cannot inspect group")):
            with self.assertRaises(acceptance.CleanupError) as caught:
                acceptance.process(["unused"], Path.cwd(), {}, None)
            self.assertIsInstance(caught.exception.__context__.__context__, acceptance.Interrupted)
        self.assertEqual(previous, {sig: signal.getsignal(sig) for sig in previous})
