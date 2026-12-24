"""Check the GitHub module roots and descendants using small HTML fixtures."""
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


def page(section, public=False):
    imports, sources = checker.expected_metas(section)
    repo = checker.REPOSITORIES.get(section if public else "go-ublk", checker.REPOSITORIES["go-ublk"])
    metas = (
        f'<meta name="go-import" content="{imports[0]}">'
        f'<meta name="go-source" content="{sources[0]}">' if imports else ""
    )
    return (f'<html><head>{metas}</head><body><a href="{repo}">GitHub</a>'
            f'<a href="{checker.EDIT_BASE}fixture.md">Edit</a></body></html>')


class ModulePathTests(unittest.TestCase):
    def check(self, pages, valid, diagnostic="", public=False):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            config = root / "hugo.toml"
            config.write_text(f"[params]\nlibPublic = {str(public).lower()}\n")
            for name, contents in pages.items():
                target = root / name
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(contents)
            result = subprocess.run([sys.executable, "-B", str(CHECKER), str(root), "--config", str(config)],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode == 0, valid, result.stdout + result.stderr)
            self.assertIn(diagnostic, result.stdout + result.stderr)

    def pages(self, public=False):
        return {name: page(name.split("/")[0], public) for name in (
            "go-ublk/index.html", "go-ublk/guide/index.html",
            "lib-ublk/index.html", "lib-ublk/bindings/go/index.html",
        )}

    def test_both_roots_and_descendants(self):
        self.check(self.pages(), True, "4 Go module pages")

    def test_module_requires_metadata(self):
        for tag in ("go-import", "go-source"):
            for name in self.pages():
                with self.subTest(page=name, tag=tag):
                    pages = self.pages()
                    pages[name] = pages[name].replace(f'name="{tag}"', 'name="absent"')
                    self.check(pages, False, f"wrong {tag}")

    def test_invalid_metadata(self):
        name = "lib-ublk/bindings/go/index.html"
        for mutation, transform, diagnostic in [
            ("wrong module", lambda s: s.replace("lib-ublk git ", "go-ublk git "), "wrong go-import"),
            ("wrong source", lambda s: s.replace("/tree/main", "/tree/wrong"), "wrong go-source"),
            ("late", lambda s: s.replace('<meta name="go-source"', '<script></script><meta name="go-source"'), "go-source must precede"),
            ("duplicate", lambda s: s.replace('</head>', s[s.index('<meta name="go-source"'):s.index('</head>')] + '</head>'), "wrong go-source"),
        ]:
            with self.subTest(mutation=mutation):
                pages = self.pages()
                pages[name] = transform(pages[name])
                self.check(pages, False, diagnostic)

    def test_other_pages_do_not_claim_a_module(self):
        pages = self.pages()
        pages["index.html"] = page("")
        self.check(pages, True)
        pages["index.html"] = page("go-ublk")
        self.check(pages, False, "wrong go-import")

    def test_unpublished_library_is_never_linked(self):
        for link in ("https://github.com/ehrlich-b/lib-ublk",
                     "https://github.com/ehrlich-b/lib-ublk/releases"):
            for name in self.pages():
                with self.subTest(page=name, link=link):
                    pages = self.pages()
                    pages[name] = pages[name].replace("</body>", f'<a href="{link}">lib</a></body>')
                    self.check(pages, False, "link to lib-ublk, which is not public")

    def test_published_library_is_linked_from_its_pages(self):
        self.check(self.pages(public=True), True, public=True)
        self.check(self.pages(), False, "missing visible GitHub repository link", public=True)

    def test_requires_real_binding_page(self):
        pages = self.pages()
        del pages["lib-ublk/bindings/go/index.html"]
        self.check(pages, False, "missing module page: lib-ublk/bindings/go/index.html")


if __name__ == "__main__":
    unittest.main()
