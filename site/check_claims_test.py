"""Show that check-claims.py fails when a date or version on a page changes."""
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest

CHECKER = Path(__file__).with_name("check-claims.py")
spec = importlib.util.spec_from_file_location("claims_checker", CHECKER)
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)

GOOD = ('<p>The latest release is v0.3.0, tagged <time datetime="2026-11-01">Nov 1, 2026</time>'
        '</p><p>Linux 6.12.3</p>')


def record(value):
    return {"source": "record", "value": value, "line": f"recorded {value}", "url": "fixture"}


class ClaimTests(unittest.TestCase):
    def problems(self, releases=GOOD, library="lib-ublk is not public yet", facts=None,
                 extra=()):
        claims = {"facts": facts or {"tag": record("v0.3.0"), "tagged": record("2026-11-01"),
                                     "other": record("2026-10-04"), "kernel": record("6.12.3")},
                  "kernels": {"go-ublk/releases/index.html": ["6.12.3=kernel"]},
                  "pages": {name: ["v0.3.0=tag", "2026-11-01=tagged", "Nov 1, 2026=tagged"]
                            for name in ("README.md", "go-ublk/releases/index.html")}}
        with tempfile.TemporaryDirectory(prefix="ublk-claims-") as temporary:
            root = Path(temporary)
            for name, text in (("go-ublk/releases/index.html", releases),
                               ("lib-ublk/index.html", library),
                               ("quickstart/index.html", "lib-ublk is not public yet"),
                               *extra):
                (root / name).parent.mkdir(parents=True, exist_ok=True)
                (root / name).write_text(text)
            (root / "README.md").write_text(
                "The latest release is **v0.3.0**, tagged 2026-11-01 (Nov 1, 2026).\n")
            original = checker.latest_tag
            checker.latest_tag = lambda root: "v0.3.0"
            try:
                return checker.check(root, claims, root / "README.md")[0]
            finally:
                checker.latest_tag = original

    def assert_fails(self, diagnostic, **kwargs):
        problems = self.problems(**kwargs)
        self.assertTrue(any(diagnostic in p for p in problems), problems)

    def test_agreeing_pages_pass(self):
        self.assertEqual(self.problems(), [])

    def test_a_changed_date_fails(self):
        for other in ("2026-11-02", "2026-10-04"):  # unknown, and another fact's value
            with self.subTest(date=other):
                self.assert_fails("releases/index.html: token 2",
                                  releases=GOOD.replace('datetime="2026-11-01"', f'datetime="{other}"'))

    def test_a_changed_version_fails(self):
        self.assert_fails("token 1 is 'v0.2.0'", releases=GOOD.replace("v0.3.0", "v0.2.0"))

    def test_an_added_or_removed_date_fails(self):
        self.assert_fails("token 4 is 'December 19, 2026'",
                          releases=GOOD + "<p>Since December 19, 2026</p>")
        self.assert_fails("where site/claims.json lists 'Nov 1, 2026'",
                          releases=GOOD.replace(">Nov 1, 2026<", ">recently<"))

    def test_a_source_that_disagrees_fails(self):
        self.assert_fails("disagrees with tagged",
                          facts={"tag": record("v0.3.0"), "tagged": record("2026-11-03")})

    def test_saying_v020_is_current_fails(self):
        self.assert_fails("says v0.2.0 is current",
                          library="lib-ublk is not public yet. The current release is v0.2.0.")

    def test_saying_v030_is_planned_fails(self):
        self.assert_fails("says v0.3.0 is not out",
                          library="lib-ublk is not public yet. Planned v0.3.0 install.")

    def test_missing_statement_fails(self):
        self.assert_fails("missing the statement", library="lib-ublk is here")

    def test_an_undated_statement_about_a_distribution_fails(self):
        for text in ("7.0.0-38 current", "7.0.0-39 (proposed)", "6.12 (7.2 in trixie-backports)"):
            with self.subTest(text=text):
                self.assert_fails("without a date",
                                  library=f"lib-ublk is not public yet. {text}")

    def test_what_ubuntu_ships_must_match_the_capture(self):
        fetched = checker.json.loads((checker.ROOT / checker.EVIDENCE).read_text())["fetched"]
        for text in ("7.0.0-38 was in noble-updates on " + fetched,
                     "7.0.0-56 was in noble-updates on 2001-01-01"):
            with self.subTest(text=text):
                self.assert_fails("missing the statement",
                                  extra=[("guide/kernel-versions/index.html", text)])

    def test_dates_in_every_form(self):
        for token, value in (("2026-11-01", "2026-11-01"), ("Nov 1, 2026", "2026-11-01"),
                             ("November 1, 2026", "2026-11-01"), ("October 10", "2026-10-10"),
                             ("October 2026", "2026-10-04")):
            with self.subTest(token=token):
                self.assertEqual(checker.tokens(f"on {token}.")[0], [token])
                self.assertTrue(checker.agrees(token, value))
                self.assertFalse(checker.agrees(token, "2025-01-02"))

    def test_kernel_versions_are_told_apart(self):
        self.assertEqual(checker.tokens("Linux 6.12.3 and v7.3-rc5, go-ublk v0.3.0"),
                         (["v0.3.0"], ["6.12.3", "v7.3-rc5"]))

    def test_a_changed_kernel_version_fails(self):
        self.assert_fails("releases/index.html: kernel version 1 is '6.12.4'",
                          releases=GOOD.replace("6.12.3", "6.12.4"))

    def test_an_added_or_removed_kernel_version_fails(self):
        self.assert_fails("kernel version 2 is '7.2.8'", releases=GOOD + "<p>7.2.8</p>")
        self.assert_fails("kernel version 1 is nothing", releases=GOOD.replace("Linux 6.12.3", "Linux"))

    def test_a_generated_page_must_match_its_data(self):
        page = "reference/matrix/index.html"
        original = checker.GENERATED[page]
        checker.GENERATED[page] = lambda root: checker.kernel_counts("6.8.12 6.8.12")
        try:
            self.assertEqual(self.problems(extra=[(page, "6.8.12 and 6.8.12")]), [])
            self.assert_fails("'6.8.13' is not in the page's data", extra=[(page, "6.8.12 and 6.8.13")])
            self.assert_fails("'6.8.12' of the data is not on the page", extra=[(page, "6.8.12")])
        finally:
            checker.GENERATED[page] = original


if __name__ == "__main__":
    unittest.main()
