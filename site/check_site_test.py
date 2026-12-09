"""Regression tests for byte-for-byte quickstart verification."""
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
        self.lib = self.page.parent / "lib"
        self.example = self.lib / EXAMPLE_PATH
        self.example.parent.mkdir(parents=True)
        self.example.write_bytes(EXAMPLE)

    def files(self):
        return checker.quickstarts(self.lib)["pages"][0]["files"]

    def render(self, source):
        literal = escape(source.decode("utf-8")).replace("\r", "&#13;")
        self.page.write_text(
            f'<pre><code data-quickstart-file="{EXAMPLE_PATH}">{literal}</code></pre>',
            encoding="utf-8",
        )

    def test_accepts_exact_bytes_after_html_decoding(self):
        self.render(EXAMPLE)
        checker.check_quickstart(self.page, self.files())

    def test_rejects_one_changed_byte(self):
        self.render(EXAMPLE.replace(b"puts", b"pets"))
        with self.assertRaisesRegex(ValueError, "quickstart bytes differ"):
            checker.check_quickstart(self.page, self.files())

    def test_rejects_stale_page_after_a_source_edit(self):
        self.render(EXAMPLE)
        self.example.write_bytes(EXAMPLE.replace(b"puts", b"pets"))
        with self.assertRaisesRegex(ValueError, "quickstart bytes differ"):
            checker.check_quickstart(self.page, self.files())

    def test_rejects_stale_page_after_a_source_addition(self):
        self.render(EXAMPLE)
        self.example.with_name("ram.h").write_bytes(b"/* RAM disk */\n")
        with self.assertRaisesRegex(ValueError, "file list differs"):
            checker.check_quickstart(self.page, self.files())

    def test_requires_notice_without_code_for_missing_examples(self):
        self.example.unlink()
        self.page.write_text(f"<p data-quickstart-pending>{checker.PENDING}</p>")
        checker.check_quickstart(self.page, self.files())
        with self.page.open("a") as page:
            page.write("<pre><code>fake example</code></pre>")
        with self.assertRaisesRegex(ValueError, "notice with no example code"):
            checker.check_quickstart(self.page, self.files())


if __name__ == "__main__":
    unittest.main()
