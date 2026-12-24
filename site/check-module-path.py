#!/usr/bin/env python3
"""Verify GitHub Go discovery metadata and repository links in the built site."""
import argparse
from html.parser import HTMLParser
from pathlib import Path
import tomllib

REPOSITORIES = {
    name: f"https://github.com/ehrlich-b/{name}" for name in ("go-ublk", "lib-ublk")
}
MODULE_PAGES = (
    "go-ublk/index.html", "lib-ublk/index.html", "lib-ublk/bindings/go/index.html"
)
EDIT_BASE = f"{REPOSITORIES['go-ublk']}/edit/main/site/content/"
HUGO_CONFIG = Path(__file__).resolve().with_name("hugo.toml")


def lib_public(config=HUGO_CONFIG):
    with open(config, "rb") as file:
        return tomllib.load(file)["params"]["libPublic"]


def expected_metas(section):
    if section not in REPOSITORIES:
        return [], []
    module = f"ublk.ehrlich.dev/{section}"
    repo = REPOSITORIES[section]
    return (
        [f"{module} git {repo}.git"],
        [f"{module} {repo} {repo}/tree/main{{/dir}} {repo}/blob/main{{/dir}}/{{file}}#L{{line}}"],
    )


class Page(HTMLParser):
    # The site minifier may omit optional head/body tags. The first script,
    # style or body element is still the end of the discovery metadata region.
    def __init__(self):
        super().__init__()
        self.raw_seen = False
        self.imports = []
        self.sources = []
        self.links = set()

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if tag in {"script", "style", "body", "header", "main", "a"}:
            self.raw_seen = True
        if tag == "meta" and attrs.get("name") in {"go-import", "go-source"}:
            name = attrs["name"]
            if self.raw_seen:
                raise ValueError(f"{name} must precede raw script/style and body content")
            values = self.imports if name == "go-import" else self.sources
            values.append(attrs.get("content"))
        if tag == "a" and attrs.get("href"):
            self.links.add(attrs["href"])

    def handle_endtag(self, tag):
        if tag == "head":
            self.raw_seen = True


def check_page(text, section, public):
    page = Page()
    page.feed(text)
    imports, sources = expected_metas(section)
    if page.imports != imports:
        raise ValueError(f"wrong go-import metadata {page.imports}")
    if page.sources != sources:
        raise ValueError(f"wrong go-source metadata {page.sources}")
    library = REPOSITORIES["lib-ublk"]
    # While lib-ublk has no public repository, its pages link to go-ublk and
    # nothing on the site may link to the address that does not exist.
    if not public and any(link == library or link.startswith(library + "/") for link in page.links):
        raise ValueError("link to lib-ublk, which is not public")
    wanted = REPOSITORIES.get(section, REPOSITORIES["go-ublk"]) if public else REPOSITORIES["go-ublk"]
    if wanted not in page.links:
        raise ValueError("missing visible GitHub repository link")
    if any("gitlab.com/ehrlich-b/" in link.lower() for link in page.links):
        raise ValueError("repository link still points to GitLab")
    return page


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("public", type=Path, nargs="?", default=Path("site/public"))
    parser.add_argument("--config", type=Path, default=HUGO_CONFIG)
    args = parser.parse_args()
    root = args.public
    public = lib_public(args.config)
    for name in MODULE_PAGES:
        if not (root / name).is_file():
            raise SystemExit(f"missing module page: {name}")

    checked = 0
    for path in sorted(root.rglob("*.html")):
        relative = path.relative_to(root)
        section = relative.parts[0]
        try:
            page = check_page(path.read_text(encoding="utf-8"), section, public)
            if relative.name == "index.html" and relative.parent != Path("."):
                if not any(link.startswith(EDIT_BASE) for link in page.links):
                    raise ValueError("missing GitHub edit link")
        except ValueError as error:
            raise SystemExit(f"{relative}: {error}") from error
        checked += bool(expected_metas(section)[0])
    print(f"PASS: {checked} Go module pages with GitHub discovery metadata and repository links")


if __name__ == "__main__":
    main()
