"""Device-free tests of receipt completeness and the host boundary."""

import unittest

from receipt import ROWS, validate_rows
from run import allowed_host


class ReceiptRowsTest(unittest.TestCase):
    def setUp(self):
        self.rows = [{"id": row, "status": "PASS"} for row in ROWS]

    def test_accepts_complete_passing_rows(self):
        validate_rows(self.rows, require_pass=True)

    def test_rejects_missing_row(self):
        del self.rows[3]
        with self.assertRaisesRegex(ValueError, "missing"):
            validate_rows(self.rows, require_pass=True)

    def test_rejects_skipped_row(self):
        self.rows[3]["status"] = "SKIP"
        with self.assertRaisesRegex(ValueError, "expected PASS or FAIL"):
            validate_rows(self.rows, require_pass=True)

    def test_rejects_failed_row_for_qualification(self):
        self.rows[3]["status"] = "FAIL"
        validate_rows(self.rows, require_pass=False)
        with self.assertRaisesRegex(ValueError, "FAIL"):
            validate_rows(self.rows, require_pass=True)


class HostBoundaryTest(unittest.TestCase):
    def test_guest_requires_exact_unprivileged_forge2_host(self):
        self.assertTrue(allowed_host("forge2-vm", 1000))
        for host, uid in (("forge", 1000), ("rig", 1000), ("other-forge2-vm", 1000), ("forge2-vm", 0)):
            with self.subTest(host=host, uid=uid):
                self.assertFalse(allowed_host(host, uid))
