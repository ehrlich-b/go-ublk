import copy
import json
from pathlib import Path
import stat
import tempfile
import types
import unittest

from build_fixture import build
import raw_floor as floor

HERE = Path(__file__).resolve().parent


class AccessTests(unittest.TestCase):
    def test_rejects_other_character_devices_and_empty_list(self):
        for paths in ([], ["/dev/null"], ["/dev/ublkc0", "/dev/ublkc0"]):
            with self.subTest(paths=paths), self.assertRaises(ValueError):
                floor.check_access(paths, uid=1000)

    def test_refuses_root_without_stat(self):
        def unexpected(*args):
            self.fail("stat attempted as root")
        with self.assertRaisesRegex(ValueError, "refuse root"):
            floor.check_access(["/dev/ublkc0"], uid=0, stat_fn=unexpected)

    def test_permissions_and_char_device_required(self):
        paths = []
        def metadata(path):
            paths.append(path)
            return types.SimpleNamespace(st_mode=stat.S_IFCHR | 0o600)
        with self.assertRaisesRegex(ValueError, "administrator must grant"):
            floor.check_access(["/dev/ublkc0"], uid=1000, stat_fn=metadata,
                               access_fn=lambda *args: False)
        with self.assertRaisesRegex(ValueError, "not a character"):
            floor.check_access(["/dev/ublkc0"], uid=1000,
                               stat_fn=lambda _: types.SimpleNamespace(st_mode=stat.S_IFREG))
        floor.check_access(["/dev/ublkc0"], uid=1000, stat_fn=metadata,
                           access_fn=lambda *args: True)
        self.assertEqual(paths[-2:], ["/dev/ublk-control", "/dev/ublkc0"])


class MatrixTests(unittest.TestCase):
    def setUp(self):
        self.config = json.loads((HERE / "topology.example.json").read_text())

    def test_matrix_and_aa_order(self):
        p = floor.plan(self.config)
        self.assertEqual(len(p["runs"]), 960)
        self.assertTrue(all(r["phase"] != "compare" for r in p["runs"][:320]))
        cells = {(r["target"], r["queues"], r["rw"], r["depth"]) for r in p["runs"][320:]}
        self.assertEqual(len(cells), 128)
        for run in p["runs"]:
            self.assertEqual(len(run["queue_cpus"]), run["queues"])
            self.assertEqual(int(run["options"]["size"]) * run["queues"], floor.SIZE)
            self.assertEqual(run["options"]["direct"], "1")

    def test_rejects_overlapping_cpu_sets_and_duplicate_devices(self):
        self.config["fio_cpus"] = self.config["queue_cpus"]
        with self.assertRaisesRegex(ValueError, "disjoint"):
            floor.plan(self.config)
        self.config = json.loads((HERE / "topology.example.json").read_text())
        self.config["devices"]["zram"] = self.config["devices"]["brd"]
        with self.assertRaisesRegex(ValueError, "distinct"):
            floor.plan(self.config)


class ReportTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory(prefix="raw-floor-test-")
        cls.root = Path(cls.tmp.name)
        cls.plan, cls.manifest = build(cls.root,
                                      json.loads((HERE / "topology.example.json").read_text()),
                                      json.loads((HERE / "fio.synthetic.json").read_text()))

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def test_synthetic_veto_and_noise(self):
        report = floor.analyze(self.plan, self.manifest, self.root)
        self.assertIn("SYNTHETIC", report["status"])
        self.assertEqual(len(report["cells"]), 128)
        row = next(r for r in report["cells"] if r["target"] == "go-ublk")
        self.assertAlmostEqual(row["metrics"]["iops"], 51)
        self.assertAlmostEqual(row["metrics"]["iops_run_p99"], 52)
        self.assertAlmostEqual(row["floors"]["brd"]["iops"]["ratio"], .5)
        self.assertGreater(row["aa_noise_fraction"]["iops"], .14)
        for r in report["cells"]:
            for metrics in r["floors"].values():
                self.assertTrue(all(not m["resolved"] for m in metrics.values()))

    def test_noise_suppresses_small_differences(self):
        m = copy.deepcopy(self.manifest)
        m["synthetic"] = False  # Only exercise arithmetic; never emit a real report.
        report = floor.analyze(self.plan, m, self.root)
        row = next(r for r in report["cells"] if r["target"] == "zram")
        self.assertFalse(row["floors"]["brd"]["iops"]["resolved"])
        row = next(r for r in report["cells"] if r["target"] == "go-ublk")
        self.assertTrue(row["floors"]["brd"]["iops"]["resolved"])

    def test_rejects_missing_reordered_failed_and_tampered_receipts(self):
        for kind, message in (("missing", "incomplete"), ("order", "run order"),
                              ("failed", "failed command"), ("hash", "hash mismatch"),
                              ("overlap", "overlapping"), ("argv", "command receipt"),
                              ("path", "outside input")):
            with self.subTest(kind=kind):
                m = copy.deepcopy(self.manifest)
                if kind == "missing":
                    m["runs"].pop()
                elif kind == "order":
                    m["runs"][0], m["runs"][320] = m["runs"][320], m["runs"][0]
                elif kind == "failed":
                    m["runs"][0]["exit_code"] = 1
                elif kind == "hash":
                    m["runs"][0]["sha256"] = "0" * 64
                elif kind == "overlap":
                    m["runs"][1]["started_ns"] = 1
                elif kind == "argv":
                    m["runs"][0]["argv"] = ["fio", "--direct=0"]
                else:
                    m["runs"][0]["fio"] = "../escape.json"
                with self.assertRaisesRegex(ValueError, message):
                    floor.analyze(self.plan, m, self.root)

    def test_rejects_bad_fio_and_nonfinite_metrics(self):
        run = self.plan["runs"][0]
        original = json.loads((self.root / self.manifest["runs"][0]["fio"]).read_text())
        for kind in ("error", "options", "short", "nan", "percentile"):
            with self.subTest(kind=kind):
                doc = copy.deepcopy(original)
                job = doc["jobs"][0]
                if kind == "error":
                    job["error"] = 5
                elif kind == "options":
                    job["job options"]["direct"] = "0"
                elif kind == "short":
                    job["read"]["runtime"] = 10
                elif kind == "nan":
                    job["read"]["iops"] = float("nan")
                else:
                    job["read"]["lat_ns"]["percentile"]["99.000000"] = 1
                with self.assertRaises(ValueError):
                    floor.fio_metrics(doc, run)


if __name__ == "__main__":
    unittest.main()
