"""Regression tests for byte-for-byte quickstart verification."""
import hashlib
from html import escape
import importlib.util
from pathlib import Path
import tempfile
import unittest

CHECKER = Path(__file__).with_name("check-site.py")
spec = importlib.util.spec_from_file_location("site_checker", CHECKER)
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)

EXAMPLE = b"\n\tputs(\"<tag> &amp; \xc3\xa9\"); \r\n"
EXAMPLE_PATH = "examples/quickstart/c/ram.c"


class QuickstartTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.page = Path(temporary.name) / "index.html"

    def render(self, source):
        literal = escape(source.decode("utf-8")).replace("\r", "&#13;")
        self.page.write_text(
            f'<pre><code data-quickstart-file="{EXAMPLE_PATH}">{literal}</code></pre>',
            encoding="utf-8",
        )
        return [{"path": EXAMPLE_PATH, "sha256": hashlib.sha256(EXAMPLE).hexdigest()}]

    def test_accepts_exact_bytes_after_html_decoding(self):
        checker.check_quickstart(self.page, self.render(EXAMPLE))

    def test_rejects_one_changed_byte(self):
        expected = self.render(EXAMPLE.replace(b"puts", b"pets"))
        with self.assertRaisesRegex(ValueError, "quickstart bytes differ"):
            checker.check_quickstart(self.page, expected)

    def test_requires_notice_without_code_for_missing_examples(self):
        self.page.write_text(f"<p data-quickstart-pending>{checker.PENDING}</p>")
        checker.check_quickstart(self.page, [])
        with self.page.open("a") as page:
            page.write("<pre><code>fake example</code></pre>")
        with self.assertRaisesRegex(ValueError, "notice with no example code"):
            checker.check_quickstart(self.page, [])


if __name__ == "__main__":
    unittest.main()
