"""Device-free contract tests for the generated-site link checker."""
import os
import pathlib
import subprocess
import sys
import tempfile
import unittest

CHECKER = pathlib.Path(os.environ.get("SITE_LINK_CHECKER", pathlib.Path(__file__).with_name("check-links.py")))


class LinkCheckerTests(unittest.TestCase):
    def check(self, pages, expected, message):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            for name, body in pages.items():
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(body)
            result = subprocess.run([sys.executable, str(CHECKER), str(root)],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, expected, result.stdout + result.stderr)
            self.assertIn(message, result.stdout)

    def test_valid_pages_and_assets(self):
        self.check({"index.html": '<a href="/guide/#target">go</a><img src="/icon.svg">',
                    "guide/index.html": '<h1 id="target">Guide</h1><a href="https://example.org/">external</a>',
                    "icon.svg": "<svg></svg>"}, 0, "checked 2 pages: 0 problem(s)")

    def test_empty_build_fails(self):
        self.check({}, 1, "no HTML pages")

    def test_missing_page_fails(self):
        self.check({"index.html": '<a href="/absent/">broken</a>'}, 1, "broken link")

    def test_missing_anchor_fails(self):
        self.check({"index.html": '<a href="#absent">broken</a>'}, 1, "missing anchor")

    def test_duplicate_id_fails(self):
        self.check({"index.html": '<p id="same"></p><p id="same"></p>'}, 1, "duplicate id")

    def test_unexpanded_shortcode_fails(self):
        self.check({"index.html": "HAHAHUGOSHORTCODE-test"}, 1, "unexpanded shortcode")


if __name__ == "__main__":
    unittest.main()
