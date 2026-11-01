"""Check discovery on the module root and descendants using tiny HTML fixtures."""
import importlib.util
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

CHECKER = Path(__file__).with_name("check-module-path.py")
spec = importlib.util.spec_from_file_location("module_path_checker", CHECKER)
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)


def page():
    return (f'<html><head><meta name="go-import" content="{checker.MODULE} git {checker.REPO}.git">'
            f'<meta name="go-source" content="{checker.SOURCE}"></head>'
            f'<body><a href="{checker.REPO}">GitLab</a></body></html>')


class ModulePathTests(unittest.TestCase):
    def check(self, pages, valid, diagnostic=""):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            for name, contents in pages.items():
                target = root / name
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(contents)
            result = subprocess.run([sys.executable, str(CHECKER), str(root)],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode == 0, valid, result.stdout + result.stderr)
            self.assertIn(diagnostic, result.stdout + result.stderr)

    def pages(self):
        return {"go-ublk/index.html": page(), "go-ublk/guide/index.html": page()}

    def test_root_and_descendant(self):
        self.check(self.pages(), True, "2 pages with discovery metadata")

    def test_module_index_rejects_missing_metadata(self):
        for tag in ("go-import", "go-source"):
            with self.subTest(tag=tag):
                pages = self.pages()
                pages["go-ublk/index.html"] = pages["go-ublk/index.html"].replace(f'name="{tag}"', 'name="absent"')
                self.check(pages, False, f"wrong {tag}")

    def test_source_metadata_rejections(self):
        for name in self.pages():
            for mutation, transform, diagnostic in [
                ("missing", lambda s: s.replace('name="go-source"', 'name="absent"'), "wrong go-source"),
                ("wrong", lambda s: s.replace("/-/tree/main", "/-/tree/wrong"), "wrong go-source"),
                ("late", lambda s: s.replace('<meta name="go-source"', '<script></script><meta name="go-source"'), "go-source must precede"),
                ("duplicate", lambda s: s.replace('</head>', f'<meta name="go-source" content="{checker.SOURCE}"></head>'), "wrong go-source"),
            ]:
                with self.subTest(page=name, mutation=mutation):
                    pages = self.pages()
                    pages[name] = transform(pages[name])
                    self.check(pages, False, diagnostic)

    def test_non_module_page_requires_discovery_metadata(self):
        pages = self.pages()
        pages["index.html"] = page()
        self.check(pages, True)
        pages["index.html"] = f'<a href="{checker.REPO}">GitLab</a>'
        self.check(pages, False, "wrong go-import")



if __name__ == "__main__":
    unittest.main()
