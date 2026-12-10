"""Regression tests for byte-for-byte quickstart verification."""
from html import escape
import importlib.util
from pathlib import Path
import subprocess
import tempfile
import unittest

CHECKER = Path(__file__).with_name("check-site.py")
spec = importlib.util.spec_from_file_location("site_checker", CHECKER)
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)

EXAMPLE = (b"#include <stdio.h>\r\n\r\nint main(void) {\r\n"
           b"\tputs(\"<tag> &amp; \xc3\xa9\"); \r\n\treturn 0;\r\n}\r\n")
EXAMPLE_PATH = "examples/quickstart/c/ram.c"


class QuickstartTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.page = Path(temporary.name) / "index.html"
        self.lib = self.page.parent / "lib"
        self.example = self.lib / EXAMPLE_PATH

    def git(self, *args, cwd=None):
        return subprocess.run(["git", "-C", str(cwd or self.lib), *args], check=True,
                              capture_output=True)

    def checkout(self, *, example=True, name="lib_ublk"):
        self.lib.mkdir()
        for filename, contents in {
            "build.zig.zon": f".{{\n    .name = .{name},\n}}\n".encode(),
            "src/ublk.h": b"#define UBLK_ABI_MAJOR 0u\n",
            "examples/README.md": b"# Examples\n",
        }.items():
            path = self.lib / filename
            path.parent.mkdir(exist_ok=True)
            path.write_bytes(contents)
        if example:
            self.example.parent.mkdir(parents=True)
            self.example.write_bytes(EXAMPLE)
        self.git("init", "-q")
        self.git("add", ".")
        self.git("-c", "user.name=Site Tests", "-c", "user.email=site@example.org",
                 "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false",
                 "commit", "-qm", "Add fixture source.")

    def files(self):
        return checker.quickstarts(self.lib)["pages"][0]["files"]

    def render(self, source):
        literal = escape(source.decode("utf-8")).replace("\r", "&#13;")
        self.page.write_text(
            f'<pre><code data-quickstart-file="{EXAMPLE_PATH}">{literal}</code></pre>',
            encoding="utf-8",
        )

    def test_accepts_exact_bytes_after_html_decoding(self):
        self.checkout()
        self.render(EXAMPLE)
        checker.check_quickstart(self.page, self.files())

    def test_rejects_one_changed_byte(self):
        self.checkout()
        self.render(EXAMPLE.replace(b"puts", b"pets"))
        with self.assertRaisesRegex(ValueError, "quickstart bytes differ"):
            checker.check_quickstart(self.page, self.files())

    def test_rejects_stale_page_after_a_source_edit(self):
        self.checkout()
        self.render(EXAMPLE)
        self.example.write_bytes(EXAMPLE.replace(b"puts", b"pets"))
        with self.assertRaisesRegex(ValueError, "quickstart bytes differ"):
            checker.check_quickstart(self.page, self.files())

    def test_rejects_stale_page_after_a_source_addition(self):
        self.checkout()
        self.render(EXAMPLE)
        self.example.with_name("ram.h").write_bytes(b"/* RAM disk */\n")
        with self.assertRaisesRegex(ValueError, "file list differs"):
            checker.check_quickstart(self.page, self.files())

    def test_requires_notice_without_code_for_missing_examples(self):
        self.checkout(example=False)
        self.page.write_text(f"<p data-quickstart-pending>{checker.PENDING}</p>")
        checker.check_quickstart(self.page, self.files())
        with self.page.open("a") as page:
            page.write("<pre><code>fake example</code></pre>")
        with self.assertRaisesRegex(ValueError, "notice with no example code"):
            checker.check_quickstart(self.page, self.files())

    def test_rejects_missing_or_unrelated_reference(self):
        with self.assertRaisesRegex(ValueError, "expected a lib-ublk Git checkout"):
            self.files()
        self.lib.mkdir()
        with self.assertRaisesRegex(ValueError, "expected .*lib-ublk Git checkout"):
            self.files()
        self.git("init", "-q")
        with self.assertRaisesRegex(ValueError, "expected a lib-ublk Git checkout"):
            self.files()

    def test_rejects_other_packages_and_nested_paths(self):
        self.checkout(name="other_project")
        with self.assertRaisesRegex(ValueError, "expected the lib_ublk package"):
            self.files()
        with self.assertRaisesRegex(ValueError, "expected the root"):
            checker.quickstarts(self.lib / "examples")

    def test_rejects_checkout_missing_committed_quickstart(self):
        self.checkout()
        partial = self.lib.with_name("partial")
        self.git("clone", "-q", "--no-checkout", str(self.lib), str(partial))
        self.git("checkout", "HEAD", "--", "build.zig.zon", "src/ublk.h", "examples/README.md",
                 cwd=partial)
        with self.assertRaisesRegex(ValueError, "incomplete lib-ublk checkout.*ram.c"):
            checker.quickstarts(partial)


if __name__ == "__main__":
    unittest.main()
