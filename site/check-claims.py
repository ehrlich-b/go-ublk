#!/usr/bin/env python3
"""Compare every date and product version on the built site and README with its source.

site/claims.json has two parts. "facts" name a source for a value: a Git tag, a
commit, a field of a data file, a line of a file in the repository, the date in the
path of an evidence file, or a record
of something Git cannot show. "pages" lists, for each built page and the README,
the dates and versions on it in order, each with the fact it states. The check
fails when a page's list differs from what is on the page, or when a listed
token no longer agrees with the value read from the fact's source.

Kernel versions (major 4 and up) are judged separately. A page generated from a
data file must hold exactly the versions in the data its template shows; see
GENERATED. Every other page lists its versions in order under "kernels", each
with the fact it comes from. A version that agrees with its source shows that the
source names it, not that the sentence around it is true. A fact marked
"unverified" is counted as such. The pattern does not see two-part versions
without a "v", such as "7.1 and later".

What Ubuntu and Debian ship changes by the week, so the statements about that
must be the ones site/claims-evidence.json gives, with its date;
fetch-claim-evidence.py refreshes that file. An undated "current" after a kernel
version fails.

Run "make site-check-claims". With --list, print every token with its context.
"""
import argparse
from collections import Counter
from html.parser import HTMLParser
import json
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
CLAIMS = ROOT / "site/claims.json"
FETCH = "git fetch https://github.com/ehrlich-b/go-ublk.git 'refs/tags/v*:refs/tags/v*'"
RELEASES = "site/content/go-ublk/releases.md"

MONTHS = ("January", "February", "March", "April", "May", "June", "July", "August",
          "September", "October", "November", "December")
MONTH = r"(?:%s)(?![a-z])\.?" % "|".join([*MONTHS, *(m[:3] for m in MONTHS), "Sept"])
TOKEN = re.compile(
    r"(?<![\w-])\d{4}-\d{2}-\d{2}(?![\d-])"
    rf"|\b{MONTH} \d{{1,2}}(?!\d)(?:, \d{{4}}\b)?"
    rf"|\b{MONTH} \d{{4}}\b"
    # Go and ABI versions have two parts and need their noun.
    r"|\bGo(?: language minimum)?(?: \*\*)? ?1\.\d+(?:\.\d+)?"
    r"|\bABI \d+\.\d+"
    r"|(?<![\w.\-/])v\d+\.\d+(?:\.\d+)?(?:-rc\d+)?(?![\w]|\.\d)"
    r"|(?<![\w.\-/v])\d+\.\d+\.\d+(?![\w]|\.\d|-\d)")

# Statements no page may make, whatever tokens they are built from.
FORBIDDEN = (
    (r"\b(?:latest|current|newest)(?: \w+){0,3}?(?: is|:)? v0\.2\.0\b", "says v0.2.0 is current"),
    (r"\bv0\.2\.0 is (?:the )?(?:latest|current|newest)\b", "says v0.2.0 is current"),
    (r"\bas of v0\.2\.0\b", "dates a present fact to v0.2.0"),
    (r"\b(?:planned|unreleased|unpublished)(?: \w+){0,2}? v0\.3\.0\b", "says v0.3.0 is not out"),
    (r"\bv0\.3\.0 (?:\w+ ){0,3}?(?:planned|unreleased|unpublished|not (?:yet )?(?:published|released|public))\b",
     "says v0.3.0 is not out"),
    (r"\b\d+\.\d+\.\d+-\d+,? (?:is )?current\b", "calls a kernel build current without a date"),
    (r"\b\d+\.\d+\.\d+-\d+ \(proposed\)", "leaves a build in proposed without a date"),
    (r"\b\d+\.\d+ (?:is )?in trixie-backports\b", "says what a suite holds without a date"),
)
# Statements that must be there. {latest} is the newest tag.
REQUIRED = (
    ("README.md", r"latest release is {latest}\b"),
    ("go-ublk/releases/index.html", r"latest release is {latest}\b"),
    ("lib-ublk/index.html", r"lib-ublk is not public yet"),
    ("quickstart/index.html", r"lib-ublk is not public yet"),
)
# Statements about what distributions ship, filled from claims-evidence.json and
# required of each of these pages that is built.
EVIDENCE = "site/claims-evidence.json"
SHIPPED = (
    ("guide/kernel-versions/index.html", r"{hwe70_newest} was in noble-updates on {fetched}"),
    ("guide/kernel-versions/index.html", r"trixie-backports had {trixie_backports} on {fetched}"),
    ("guide/kernel-bugs/index.html", r"{azure_newest} was in noble-updates on {fetched}"),
    ("guide/kernel-bugs/index.html", r"absent through {hwe70_read} \(changelog read {fetched}\)"),
    ("guide/kernel-bugs/index.html", r"linux-hwe-7\.0 (?:from )?{force_abort}\b"),
    ("guide/kernel-bugs/index.html", r"{cve_fixes} \(in noble-updates {cve_fixes_date}\)"),
    ("guide/kernel-versions/index.html", r"Microsoft kernel {wsl} on {fetched}"),
    ("guide/kernel-bugs/index.html", r"{wsl_tag} on {fetched}"),
    ("guide/recovery/index.html", r"through {hwe70_read} \(changelog read {fetched}\)"),
)


class Text(HTMLParser):
    """The words a reader, a tooltip or a search result shows."""
    def __init__(self):
        super().__init__()
        self.parts = []
        self.skip = 0

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        self.skip += tag in ("script", "style")
        for name in ("datetime", "title", "alt"):
            if attrs.get(name):
                self.parts.append(attrs[name])
        if tag == "meta" and attrs.get("name") == "description":
            self.parts.append(attrs.get("content") or "")

    def handle_endtag(self, tag):
        self.skip -= tag in ("script", "style")

    def handle_data(self, data):
        if not self.skip:
            self.parts.append(data)


def page_text(path):
    text = path.read_text(encoding="utf-8")
    if path.suffix == ".html":
        parser = Text()
        parser.feed(text)
        parser.close()
        # A space keeps "Nov 24, 2026" apart from the next element's words.
        text = " ".join(parser.parts)
    else:
        text = text.replace("**", "")
    return " ".join(text.split())


def normalize(token):
    """(kind, value): dates as ISO 8601, with "--MM-DD" when no year is given."""
    if re.fullmatch(r"\d{4}-\d{2}-\d{2}", token):
        return "date", token
    words = token.replace(",", "").replace(".", " ").split()
    for number, month in enumerate(MONTHS, 1):
        if words[0] in (month, month[:3]) or (words[0] == "Sept" and month == "September"):
            if len(words) == 3:
                return "date", f"{words[2]}-{number:02d}-{int(words[1]):02d}"
            if len(words[1]) == 4:
                return "date", f"{words[1]}-{number:02d}"
            return "date", f"--{number:02d}-{int(words[1]):02d}"
    return "version", re.search(r"v?\d+\.\d+(?:\.\d+)?(?:-rc\d+)?", token)[0].removeprefix("v")


def is_kernel(token):
    kind, value = normalize(token)
    return kind == "version" and int(value.split(".")[0]) >= 4


def tokens(text):
    """The dates and product versions of a text, and its kernel versions."""
    found = TOKEN.findall(text)
    return [t for t in found if not is_kernel(t)], [t for t in found if is_kernel(t)]


def kernel_counts(*texts):
    return Counter(t for text in texts for t in tokens(" ".join(str(text or "").split()))[1])


def data(root, name):
    return json.loads((root / "site/data" / name).read_text(encoding="utf-8"))


def uapi_versions(root, kind=None):
    """What the uapi-table shortcode shows, of one kind or all."""
    uapi = data(root, "uapi.json")
    shown = [i for i in uapi["items"] if kind in (None, i["kind"])]
    return kernel_counts(uapi["source"]["kernel"], *(
        text for i in shown for text in (i.get("value"), i.get("summary"), i.get("details"),
                                         i.get("notes"), i["go_ublk"].get("notes"))))


def matrix_versions(root):
    """What the matrix shortcode shows."""
    runs = data(root, "matrix.json")["runs"]
    return kernel_counts(*(run.get(k) for run in runs for k in
                           ("kernel", "upstream", "distro", "family", "boot", "accel")),
                         *(t.get(k) for run in runs for t in run.get("results") or []
                           for k in ("test", "detail")))


# Pages whose kernel versions all come from the data their template shows. A
# version written by hand on one of them fails too.
GENERATED = {
    "reference/uapi/index.html": uapi_versions,
    "guide/features/index.html": lambda root: uapi_versions(root, "feature"),
    "reference/matrix/index.html": matrix_versions,
}


def first_difference(actual, expected, listed):
    at = next((i for i, (a, b) in enumerate(zip(actual, expected)) if a != b),
              min(len(actual), len(expected)))
    now = repr(actual[at]) if at < len(actual) else "nothing"
    was = f"{expected[at]!r} ({listed[at][1]})" if at < len(expected) else "nothing"
    return at + 1, now, was


def agrees(token, value):
    kind, got = normalize(token)
    want = value.removeprefix("v")
    if kind == "date":
        if got.startswith("--"):
            return want[4:] == got[1:]
        return want == got or (len(got) == 7 and want.startswith(got + "-"))
    return got == want


def git(*args, root=ROOT):
    result = subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True)
    if result.returncode:
        raise ValueError(result.stderr.strip() or f"git {' '.join(args)} failed")
    return result.stdout.strip()


def tag_date(tag, root):
    date = git("for-each-ref", "--format=%(creatordate:short)", f"refs/tags/{tag}", root=root)
    if not date:
        raise ValueError(f"tag {tag} is not in this clone; run: {FETCH}")
    return date


def latest_tag(root):
    tags = git("tag", "--list", "v*", "--sort=-v:refname", root=root).split()
    if not tags:
        raise ValueError(f"this clone has no release tags; run: {FETCH}")
    return tags[0]


def fact_value(fact, root=ROOT):
    kind = fact["source"]
    if kind == "tag-date":
        return tag_date(fact["tag"], root)
    if kind == "tag":
        tag_date(fact["tag"], root)
        return fact["tag"]
    if kind == "commit-date":
        return git("log", "-1", "--format=%cs", fact["commit"], root=root)
    if kind == "json":
        value = json.loads((root / fact["file"]).read_text(encoding="utf-8"))
        for key in fact["path"].split("."):
            value = value[int(key)] if isinstance(value, list) else value[key]
        match = re.search(fact.get("pattern", "(.*)"), str(value))
        if not match:
            raise ValueError(f"{fact['file']}: {fact['path']} does not match {fact['pattern']}")
        return match[1]
    if kind == "file":
        match = re.search(fact["pattern"], (root / fact["file"]).read_text(encoding="utf-8"), re.M)
        if not match:
            raise ValueError(f"{fact['file']} has no line matching {fact['pattern']}")
        value = match[1]
        return normalize(value)[1] if value[:1].isalpha() and " " in value else value
    if kind == "path":
        if not (root / fact["file"]).is_file():
            raise ValueError(f"{fact['file']} is missing")
        return re.search(r"\d{4}-\d{2}-\d{2}", fact["file"])[0]
    if kind == "record":
        if fact["value"] not in fact["line"]:
            raise ValueError("record value is not in its recorded line")
        return fact["value"]
    raise ValueError(f"unknown fact source {kind!r}")


def shipped(root):
    """The values SHIPPED is filled from, escaped for a pattern."""
    evidence = json.loads((root / EVIDENCE).read_text(encoding="utf-8"))
    ubuntu, changelog = evidence["ubuntu"], evidence["hwe70_changelog"]

    def build(version):  # 7.0.0-56.56~24.04.1 is build 7.0.0-56
        return re.match(r"[\d.]+-\d+", version)[0]

    wsl = evidence["wsl2"]
    if any(line != "# CONFIG_BLK_DEV_UBLK is not set" for line in wsl["config"].values()):
        raise ValueError("WSL2 now configures ublk_drv; rewrite what the guide says about it")
    values = {
        "wsl_tag": wsl["latest_release"],
        "wsl": re.search(r"\d+\.\d+", wsl["latest_release"])[0],
        "fetched": evidence["fetched"],
        "hwe70_newest": build(ubuntu["hwe70_newest"]["version"]),
        "hwe70_read": build(changelog["through"]),
        "force_abort": build(changelog["first_version_with"]["force_abort"]),
        "cve_fixes": build(ubuntu["hwe70_cve_fixes"]["version"]),
        "cve_fixes_date": ubuntu["hwe70_cve_fixes"]["noble_updates"],
        "azure_newest": "-" + build(ubuntu["azure617_newest"]["version"]).split("-")[1],
        "trixie_backports": re.match(r"\d+\.\d+", evidence["debian"]["trixie_backports_newest"])[0],
    }
    return {name: re.escape(value) for name, value in values.items()}


def pages(site, readme):
    found = {p.relative_to(site).as_posix(): p for p in sorted(site.rglob("*.html"))}
    found["README.md"] = readme
    return found


def check_releases(root):
    """Every release heading carries its tag's date."""
    problems = []
    headings = re.findall(r"^## (v\d+\.\d+\.\d+) \((\d{4}-\d{2}-\d{2})\)$",
                          (root / RELEASES).read_text(encoding="utf-8"), re.M)
    tags = git("tag", "--list", "v*", root=root).split()
    for tag, date in headings:
        if tag not in tags:
            problems.append(f"{RELEASES}: {tag} has notes but no tag; run: {FETCH}")
        elif tag_date(tag, root) != date:
            problems.append(f"{RELEASES}: {tag} is dated {date}, the tag says {tag_date(tag, root)}")
    for tag in sorted(set(tags) - {t for t, _ in headings}):
        problems.append(f"{RELEASES}: tag {tag} has no release notes")
    return problems


def check(site, claims, readme, root=ROOT):
    """Return (problems, tokens judged, counts of kernel versions)."""
    problems, judged = [], 0
    kernel = Counter()
    values = {}
    for name, fact in claims["facts"].items():
        try:
            values[name] = fact_value(fact, root)
        except (OSError, KeyError, IndexError, ValueError) as error:
            problems.append(f"fact {name}: {error}")
    if problems:
        return problems, 0, kernel
    latest = re.escape(latest_tag(root))
    found = pages(site, readme)
    used = set()
    for name, path in found.items():
        text = page_text(path)
        actual, kernels = tokens(text)
        listed = [entry.split("=", 1) for entry in claims["pages"].get(name, [])]
        lists = [("token", actual, listed)]
        if name in GENERATED:
            try:
                expected = GENERATED[name](root)
            except (OSError, KeyError, ValueError) as error:
                problems.append(f"{name}: cannot read its data: {error!r}")
            else:
                for token in sorted((Counter(kernels) - expected).elements()):
                    problems.append(f"{name}: kernel version {token!r} is not in the page's data")
                for token in sorted((expected - Counter(kernels)).elements()):
                    problems.append(f"{name}: kernel version {token!r} of the data is not on the page")
                kernel["generated"] += len(kernels)
        else:
            lists.append(("kernel version", kernels,
                          [entry.split("=", 1) for entry in claims.get("kernels", {}).get(name, [])]))
        for what, actual, listed in lists:
            expected = [token for token, _ in listed]
            if actual != expected:
                at, now, was = first_difference(actual, expected, listed)
                problems.append(f"{name}: {what} {at} is {now} where site/claims.json lists {was}")
                continue
            for token, fact in listed:
                if fact not in values:
                    problems.append(f"{name}: {token!r} names unknown fact {fact}")
                    continue
                used.add(fact)
                if what == "token":
                    judged += 1
                elif claims["facts"][fact].get("unverified"):
                    kernel["unverified"] += 1
                else:
                    kernel["traced"] += 1
                if not agrees(token, values[fact]):
                    problems.append(f"{name}: {token!r} disagrees with {fact}, which is {values[fact]}")
        for pattern, what in FORBIDDEN:
            match = re.search(pattern, text, re.I)
            if match:
                problems.append(f"{name}: {what}: {match[0]!r}")
    try:
        values = shipped(root)
    except (OSError, KeyError, TypeError, ValueError) as error:
        return problems + [f"{EVIDENCE}: {error!r}"], judged, kernel
    required = [(name, pattern.format(latest=latest)) for name, pattern in REQUIRED]
    required += [(name, pattern.format(**values)) for name, pattern in SHIPPED if name in found]
    for name, pattern in required:
        text = page_text(found[name]) if name in found else ""
        if not re.search(pattern, text):
            problems.append(f"{name}: missing the statement /{pattern}/")
    for name in sorted(set(claims["pages"]) | set(claims.get("kernels", {}))):
        if name in found:
            continue
        problems.append(f"{name}: listed in site/claims.json but not built")
    return problems, judged, kernel


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("public", type=Path, help="the built site")
    parser.add_argument("--claims", type=Path, default=CLAIMS)
    parser.add_argument("--list", action="store_true", help="print every token, kernel versions too")
    args = parser.parse_args()
    if not (args.public / "index.html").is_file():
        raise SystemExit(f"no built site in {args.public}; run make site")
    claims = {} if args.list else json.loads(args.claims.read_text(encoding="utf-8"))
    readme = ROOT / "README.md"
    if args.list:
        for name, path in pages(args.public, readme).items():
            text = page_text(path)
            for match in TOKEN.finditer(text):
                print(f"{name}\t{match[0]}\t{text[max(0, match.start() - 60):match.end() + 30]}")
        return 0
    problems, judged, kernel = check(args.public, claims, readme)
    if not problems:
        problems = check_releases(ROOT)
    for problem in problems:
        print(problem)
    if problems:
        print(f"FAIL: {len(problems)} problem(s)")
        return 1
    print(f"PASS: {judged} dates and versions on {len(claims['pages'])} pages agree with "
          f"{len(claims['facts'])} sources; kernel versions: {kernel['traced']} hand-written ones "
          f"traced to a source, {kernel['unverified']} unverified, {kernel['generated']} on "
          f"generated pages match their data")
    return 0


if __name__ == "__main__":
    sys.exit(main())
