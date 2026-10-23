"""Strict JSON receipt validation, using explicitly synthetic non-root evidence."""
import copy
import contextlib
import io
import json
import subprocess
import sys
import unittest
from unittest.mock import patch

from test_acceptance import AcceptanceFixture, acceptance


class ValidationTests(AcceptanceFixture):
    def test_exact_scalar_types_and_required_fields(self):
        self.run_fake()
        original = json.loads((self.output / "handoff.json").read_text())
        cases = []
        for key, values in {
            "version": [True, False, "1", 1.0, None, 0, 2, [], {}],
            "uid": [True, False, "1000", 1000.0, None, 0, -1, [], {}],
            "release_complete": [True, 0, 0.0, "false", None, [], {}],
        }.items():
            for value in values:
                r = copy.deepcopy(original)
                r[key] = value
                cases.append((f"{key}={value!r}", r))
            r = copy.deepcopy(original)
            del r[key]
            cases.append((f"missing {key}", r))
        for index in range(len(original["steps"])):
            for value in [False, True, "0", 0.0, None, [], {}]:
                r = copy.deepcopy(original)
                r["steps"][index]["exit_code"] = value
                cases.append((f"exit {index}={value!r}", r))
            r = copy.deepcopy(original)
            del r["steps"][index]["exit_code"]
            cases.append((f"missing exit {index}", r))
        for claim in original["claims"]:
            for value in [True, 0, 0.0, "false", None, [], {}]:
                r = copy.deepcopy(original)
                r["claims"][claim] = value
                cases.append((f"claim {claim}={value!r}", r))
            r = copy.deepcopy(original)
            del r["claims"][claim]
            cases.append((f"missing claim {claim}", r))
        for label, receipt in cases:
            with self.subTest(label=label):
                (self.output / "handoff.json").write_text(json.dumps(receipt))
                self.assert_rejected()
                with patch.object(sys, "argv", ["offline_acceptance.py", "--verify", str(self.output)]), \
                        contextlib.redirect_stderr(io.StringIO()), contextlib.redirect_stdout(io.StringIO()):
                    self.assertEqual(acceptance.main(), 1)
        (self.output / "handoff.json").write_text(json.dumps(original))
        self.assertEqual(acceptance.verify(self.output)["uid"], 1000)

    def test_malformed_containers_and_missing_fields(self):
        self.run_fake()
        original = json.loads((self.output / "handoff.json").read_text())
        cases = [None, [], 1, "receipt"]
        for key in original:
            r = copy.deepcopy(original)
            del r[key]
            # The format intentionally permits optional descriptive metadata.
            if key in {"version", "uid", "claims", "steps", "artifacts", "repo", "source_sha",
                       "go_version", "go_environment", "kind", "offline_status", "cleanup",
                       "release_status", "release_complete", "live_gates"}:
                cases.append(r)
        for key in ["claims", "steps", "artifacts", "live_gates", "go_environment"]:
            for value in [None, [], {}, "bad", 0, False]:
                r = copy.deepcopy(original)
                r[key] = value
                cases.append(r)
        for value in [None, [], 1, "bad"]:
            r = copy.deepcopy(original)
            r["steps"][0] = value
            cases.append(r)
        r = copy.deepcopy(original)
        r["claims"]["extra"] = False
        cases.append(r)
        for index, receipt in enumerate(cases):
            with self.subTest(case=index):
                (self.output / "handoff.json").write_text(json.dumps(receipt))
                self.assert_rejected()
                result = subprocess.run([sys.executable, "-B", acceptance.__file__, "--verify", str(self.output)],
                                        capture_output=True, text=True, timeout=5)
                self.assertEqual(result.returncode, 1)
                self.assertNotIn("Traceback", result.stderr)

    def test_root_execution_refused_before_output_creation(self):
        with patch.object(acceptance.os, "geteuid", return_value=0):
            with self.assertRaisesRegex(ValueError, "non-root"):
                acceptance.Acceptance(self.repo, self.output)
        self.assertFalse(self.output.exists())

    def test_root_receipt_rejected(self):
        _, receipt, _ = self.run_fake()
        receipt["uid"] = 0
        (self.output / "handoff.json").write_text(json.dumps(receipt))
        self.assert_rejected()
