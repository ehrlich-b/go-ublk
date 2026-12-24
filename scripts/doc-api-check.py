#!/usr/bin/env python3
"""Check that the documentation describes the API of this checkout.

Four things fail the check: a documented name that the package does not have,
a documented signature or declaration that differs from the code, an exported
name added since v0.3.0 that the API page does not mention and LEFT_OUT does not
excuse, and a documented command-line flag that the program does not have.

The API is read by scripts/docapi with the Go type checker; nothing here parses
Go source. It needs no network and no ublk device.

The flags are read from the programs: each one is built and run with -h, and
nothing else. They are looked for in the commands of fenced blocks and of
ExecStart= lines, and in code spans. A span that is only a flag belongs to the
program named before it in the paragraph, or else after it; in a paragraph that
names none, any of our programs may have it. Flags written outside code are not
seen.
"""
import argparse
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
BASELINE_TAG = "v0.3.0"
BASELINE_COMMIT = "3cc01064d4b0a8a13387f2a9920e41cb2c9faf9c"
API_PAGE = "site/content/go-ublk/api.md"

# Exported names added since the baseline that the API page deliberately omits,
# each with the reason. Keep final.md's copy in step with this.
LEFT_OUT = {}

# Capitalized words the documentation puts in code spans that are not names of
# this package, each with what it is.
NOT_OURS = {
    "After": "systemd unit setting", "Before": "systemd unit setting",
    "Output": "the comment that marks a Go example's output",
    "Requires": "systemd unit setting", "Restart": "systemd unit setting",
    "RequiresMountsFor": "systemd unit setting", "TimeoutStopSec": "systemd unit setting",
}

# Documents about the inside of the library, whose words may also name
# identifiers under internal/. They are checked against that source instead.
INTERNAL_DOCS = {"docs/INTERNALS.md", "docs/KERNEL-MODEL.md"}

# Release sections describe the API of their release, which may be gone.
HISTORY = {"site/content/go-ublk/releases.md": ("## v0.2.0", "## v0.1.0")}

# Flags of other programs that the documentation names on their own, by program.
OTHER_FLAGS = {
    "go test": {"-count", "-p", "-run"},
    "scripts/docs/check-errors.py": {"--write"},
    "scripts/release/dl-ublk.py": {"--core", "--deps"},
    "kublk": {"--metadata_size", "--pi_offset", "--csum_type", "--tag_size",
              "--integrity_capable", "--integrity_reftag"},
}

# Variables whose type the documentation uses consistently.
VARIABLES = {"device": "Device", "dev": "Device", "params": "DeviceParams"}

FENCE = re.compile(r"^[ \t]*(```+|~~~+)[ \t]*([\w+-]*)[^\n]*\n(.*?)^[ \t]*\1[ \t]*$", re.M | re.S)
SPAN = re.compile(r"(?<!`)`([^`\n]+)`(?!`)")
QUALIFIED = re.compile(r"(?<![\w./-])ublk\.([A-Z]\w*)(?:\.([A-Z]\w*))?")
MEMBER = re.compile(r"^\*?(?:ublk\.)?([A-Za-z]\w*)\.([A-Z]\w*)(?![\w.])")
CALL = re.compile(r"^(?:ublk\.)?([A-Z]\w*)\((.*)\)$")
WORD = re.compile(r"^\*?(?:ublk\.)?([A-Z][a-z0-9]+(?:[A-Z][A-Za-z0-9]*)*)$")
FLAG = re.compile(r"^--?[a-z][a-z0-9_-]*(=.*)?$")
SEPARATOR = re.compile(r"&&|\|\||[|;<>]")
# Go's own flags follow these, as in `go test ./examples/ublk-loop -run X`, and
# the arguments of install(1) are only paths.
NOT_A_RUN = re.compile(r"(?:^|\s)(?:go\s+(?:test|build|vet|install)|install)\s")
EXEC = re.compile(r"^Exec\w+=[-@:+!]*(.*)$")
ITEM = re.compile(r"^\s*(?:[-*+]\s|\d+\.\s|\||#)")


def documents(root):
    paths = [root / "README.md", root / "examples/README.md",
             root / "examples/ublk-loop/README.md", root / "examples/ublk-snapshot/README.md",
             root / "cmd/ublk-feature-explain/README.md"]
    for directory in ("docs", "site/content"):
        paths += sorted((root / directory).rglob("*.md"))
    return [p.relative_to(root).as_posix() for p in paths if p.is_file()]


def without_history(name, text):
    for heading in HISTORY.get(name, ()):
        match = re.search(r"^" + re.escape(heading) + r"\b.*?(?=^## |\Z)", text, re.M | re.S)
        if match:
            # Keep the line numbers of what follows.
            text = text[:match.start()] + "\n" * match.group().count("\n") + text[match.end():]
    return text


def internal_identifiers(root):
    """Identifiers in code under internal/, and every test and fuzz function."""
    noise = re.compile(r'//[^\n]*|/\*.*?\*/|"(?:\\.|[^"\\\n])*"|`[^`]*`', re.S)
    identifiers, tests = set(), set()
    for path in sorted(root.rglob("*.go")):
        source = path.read_text(encoding="utf-8")
        tests |= set(re.findall(r"^func ((?:Test|Fuzz|Benchmark)\w+)\(", source, re.M))
        if path.relative_to(root).parts[0] == "internal":
            identifiers |= set(re.findall(r"\b[A-Za-z_]\w*", noise.sub(" ", source)))
    # Constants such as tagFetching and kindWake are written without the prefix.
    identifiers |= {re.sub(r"^(tag|kind)(?=[A-Z])", "", i) for i in identifiers}
    return identifiers, tests


def split(text):
    """Return the Go blocks, and the inline code spans outside every block."""
    blocks, spans = [], []

    def take(match):
        if match[2] in ("go", "golang"):
            blocks.append((text.count("\n", 0, match.start()) + 2, match[3]))
        return "\n" * match.group().count("\n")

    prose = FENCE.sub(take, text)
    for number, line in enumerate(prose.split("\n"), 1):
        # A pipe inside a table cell is written \|.
        spans += [(number, span.replace("\\|", "|").strip()) for span in SPAN.findall(line)]
    return blocks, spans


def snippet_for(span):
    """The declaration a span shows, if it shows one."""
    if span.startswith(("func ", "type ")):
        if span.startswith("func "):
            return span
        return span + ("{}" if span.endswith((" struct", " interface")) else "")
    if re.match(r"^[A-Z]\w*\([^()]*\b\w+(?:, \w+)* [\[\]*.\w]+", span):
        return "func " + span
    return None


def argument_count(arguments):
    depth, count = 0, 0
    for char in arguments:
        depth += char in "([{"
        depth -= char in ")]}"
        count += char == "," and depth == 0
    return count + 1 if arguments.strip() else 0


def parameters(signature):
    inner, depth = "", 0
    for char in signature[1:]:
        if char == ")" and depth == 0:
            break
        depth += char in "([{"
        depth -= char in ")]}"
        inner += char
    return inner


class Checker:
    def __init__(self, api, internal=(), tests=()):
        self.internal = set(internal)
        self.tests = set(tests)
        self.api = api
        self.types = api["types"]
        self.names = set(api["funcs"]) | set(api["values"]) | set(self.types)
        self.members = {}
        for name, entry in self.types.items():
            for member, signature in entry["methods"].items():
                self.members.setdefault(member, []).append(signature)
            for member in entry["fields"]:
                self.members.setdefault(member, [])
        self.problems = []
        self.checked = {"names": 0, "signatures": 0}

    def fail(self, where, message):
        self.problems.append(f"{where}: {message}")

    def member(self, where, type_name, member):
        self.checked["names"] += 1
        entry = self.types.get(type_name)
        if entry is None:
            self.fail(where, f"ublk has no type {type_name}")
        elif member not in entry["fields"] and member not in entry["methods"]:
            self.fail(where, f"{type_name} has no field or method {member}")

    def qualified(self, where, line):
        for name, member in QUALIFIED.findall(line):
            if member:
                self.member(where, name, member)
                continue
            self.checked["names"] += 1
            if name not in self.names:
                self.fail(where, f"ublk has no exported name {name}")

    def span(self, where, span, decls):
        if decls:
            for decl in decls:
                self.declaration(where, decl, listing=True)
            return
        match = MEMBER.match(span)
        if match:
            owner = VARIABLES.get(match[1], match[1])
            if owner in self.types:
                self.member(where, owner, match[2])
            elif owner[0].isupper() and owner not in NOT_OURS and not self.elsewhere(where, owner):
                # A field named alone, such as Zoned.ZoneSize, stands for its type.
                # Anything else fails: ublk has no such type.
                held = [e["fields"][owner].lstrip("*") for e in self.types.values() if owner in e["fields"]]
                self.member(where, next((t for t in held if t in self.types), owner), match[2])
            return
        match = CALL.match(span)
        if match:
            name, count = match[1], argument_count(match[2])
            self.checked["names"] += 1
            candidates = [self.api["funcs"][name]] if name in self.api["funcs"] else self.members.get(name)
            if name in self.types:
                return  # a conversion
            if not candidates:
                if not self.elsewhere(where, name):
                    self.fail(where, f"no function or method {name}")
            elif not any(argument_count(parameters(s)) == count or "..." in s for s in candidates):
                self.fail(where, f"{span}: {name} does not take {count} arguments")
            return
        match = WORD.match(span)
        if match and match[1] not in NOT_OURS:
            self.checked["names"] += 1
            if match[1] not in self.names and match[1] not in self.members and not self.elsewhere(where, match[1]):
                self.fail(where, f"ublk has no exported name, field or method {match[1]}")

    def elsewhere(self, where, name):
        """A name outside the public API that the source still has."""
        if re.match(r"(Test|Fuzz|Benchmark)[A-Z]", name):
            return name in self.tests
        return where.rsplit(":", 1)[0] in INTERNAL_DOCS and name in self.internal

    def declaration(self, where, decl, listing=False):
        """Compare a declaration with the code, when it is one of ours."""
        name, kind = decl["name"], decl["kind"]
        if kind == "func":
            # A function with a body is the reader's own.
            if decl["body"] or not (listing or name in self.api["funcs"]):
                return
            self.checked["signatures"] += 1
            if name in self.api["funcs"]:
                if decl["sig"] != self.api["funcs"][name]:
                    self.fail(where, f"{name} is func{self.api['funcs'][name]}, documented func{decl['sig']}")
            elif decl["sig"] not in self.members.get(name, []):
                found = " or ".join("func" + s for s in sorted(set(self.members.get(name, [])))) or "absent"
                self.fail(where, f"method {name} is {found}, documented func{decl['sig']}")
        elif kind == "method":
            entry = self.types.get(decl["recv"])
            if entry is None or decl["body"]:
                return
            self.checked["signatures"] += 1
            if entry["methods"].get(name) != decl["sig"]:
                self.fail(where, f"{decl['recv']}.{name} differs: documented func{decl['sig']}")
        elif name in self.types:
            entry = self.types[name]
            self.checked["signatures"] += 1
            if decl["sig"] in ("struct", "interface"):
                if entry["underlying"] != decl["sig"]:
                    self.fail(where, f"{name} is not a {decl['sig']}")
            elif decl["sig"] != entry["underlying"]:
                self.fail(where, f"{name} is {entry['underlying']}, documented {decl['sig']}")
            for member, type_text in decl["fields"].items():
                if entry["fields"].get(member) != type_text:
                    self.fail(where, f"field {name}.{member} is {entry['fields'].get(member, 'absent')}, "
                                     f"documented {type_text}")
            for member, signature in decl["methods"].items():
                if entry["methods"].get(member) != signature:
                    found = entry["methods"].get(member)
                    self.fail(where, f"method {name}.{member} is {'func' + found if found else 'absent'}, "
                                     f"documented func{signature}")
        elif listing:
            self.fail(where, f"ublk has no type {name}")

    def field_rows(self, where_prefix, text):
        """In a section naming `type X struct`, spans such as `F uint64` are X's fields."""
        owner = None
        for number, line in enumerate(text.split("\n"), 1):
            if line.startswith("## "):
                owner = None
            match = re.search(r"`type (\w+) struct`", line)
            if match:
                owner = match[1]
            match = re.match(r"^\| `([A-Z]\w*) ([\w.*\[\]]+)` \|", line)
            if match and owner in self.types:
                self.checked["signatures"] += 1
                found = self.types[owner]["fields"].get(match[1])
                if found != match[2]:
                    self.fail(f"{where_prefix}:{number}",
                              f"field {owner}.{match[1]} is {found or 'absent'}, documented {match[2]}")


def added_names(base, head):
    """Exported package names, fields and methods that head has and base lacks."""
    def flat(api):
        names = set(api["funcs"]) | set(api["values"]) | set(api["types"])
        for name, entry in api["types"].items():
            names |= {f"{name}.{m}" for m in [*entry["fields"], *entry["methods"]]}
        return names
    return flat(head) - flat(base)


def mentioned(name, spans):
    if "." not in name:
        return any(re.search(r"(?<![\w.])(?:ublk\.)?" + name + r"(?![\w])", s) for s in spans)
    owner, member = name.split(".")
    if any(re.search(r"(?<![\w])" + re.escape(name) + r"(?![\w])", s) for s in spans):
        return True
    # A table or sentence about the type may name the member alone.
    return mentioned(owner, spans) and any(re.match(member + r"(?:$|\(| )", s) for s in spans)


def coverage(base, head, page_text):
    blocks, spans = split(page_text)
    texts = [s for _, s in spans] + [code for _, code in blocks]
    return sorted(n for n in added_names(base, head)
                  if n not in LEFT_OUT and not mentioned(n, texts))


def program_sources(root):
    """The commands whose flags can be asked for: those that import flag."""
    found = {}
    for directory in [*sorted((root / "examples").glob("ublk-*")), root / "cmd/ublk-feature-explain"]:
        if any(re.search(r'^\s*(?:import\s+)?"flag"$', p.read_text(encoding="utf-8"), re.M)
               for p in directory.glob("*.go") if not p.name.endswith("_test.go")):
            found[directory.name] = directory.relative_to(root).as_posix()
    return found


def read_flags(directory):
    """Map each program to the flags its -h lists."""
    flags = {}
    for name, source in program_sources(ROOT).items():
        binary = directory / name
        subprocess.run(["go", "build", "-o", str(binary), "./" + source], cwd=ROOT, check=True)
        result = subprocess.run([str(binary), "-h"], cwd=directory, capture_output=True, text=True, timeout=60)
        flags[name] = set(re.findall(r"^  -([a-z][a-z0-9_-]*)", result.stdout + result.stderr, re.M))
        if not flags[name]:
            raise SystemExit(f"FAIL: {name} -h lists no flags: {result.stderr.strip()}")
    return flags


def unit_files(root):
    return sorted(p.relative_to(root).as_posix() for p in (root / "examples/systemd").iterdir() if p.is_file())


def joined(lines):
    """Join (number, line) pairs that end in a backslash, and drop comments."""
    held, start = "", 0
    for number, line in lines:
        line = re.sub(r"(^|\s)#.*", "", line).rstrip()
        start = start or number
        if line.endswith("\\"):
            held += line[:-1] + " "
            continue
        yield start, held + line
        held, start = "", 0
    if held:
        yield start, held


class FlagChecker:
    def __init__(self, flags):
        self.flags = flags
        self.problems = []
        self.checked = 0
        names = "|".join(map(re.escape, sorted(flags)))
        # The last part of a path, and not a unit (ublk-loop@0.service), a
        # directory or a file.
        self.named = re.compile(r"(?<![\w-])(" + names + r")(?![\w@/-]|\.\w)")

    def check(self, where, flag, program):
        self.checked += 1
        name = flag.split("=")[0]
        bare = name.lstrip("-")
        if program:
            if bare not in self.flags[program]:
                self.problems.append(f"{where}: {program} has no flag {name}")
        elif not any(bare in f for f in self.flags.values()) and \
                not any(name in f for f in OTHER_FLAGS.values()):
            self.problems.append(f"{where}: none of our programs has a flag {name}")

    def command(self, where, line):
        for segment in SEPARATOR.split(line):
            if NOT_A_RUN.search(segment):
                continue
            program = None
            for word in segment.split():
                word = word.strip("\"'()[]")
                last = word.rsplit("/", 1)[-1]
                if last in self.flags:
                    program = last
                elif program and FLAG.match(word):
                    self.check(where, word, program)

    def paragraph(self, path, lines):
        text = "\n".join(line for _, line in lines)
        mentions = [(m.start(), m[1]) for m in self.named.finditer(text)]
        for match in SPAN.finditer(text):
            where = f"{path}:{lines[0][0] + text.count(chr(10), 0, match.start())}"
            words = match[1].split()
            if not words:
                continue
            if FLAG.match(words[0]):
                before = [n for at, n in mentions if at < match.start()]
                after = [n for at, n in mentions if at > match.start()]
                program = before[-1] if before else after[0] if after else None
                for word in words:
                    if FLAG.match(word):
                        self.check(where, word, program)
            else:
                self.command(where, match[1])

    def markdown(self, path, text):
        for block in FENCE.finditer(text):
            if block[2] not in ("go", "golang"):
                first = text.count("\n", 0, block.start()) + 2
                for number, line in joined(enumerate(block[3].split("\n"), first)):
                    self.command(f"{path}:{number}", line)
        prose = FENCE.sub(lambda m: "\n" * m.group().count("\n"), text)
        held = []
        for number, line in enumerate(prose.split("\n"), 1):
            if held and (not line.strip() or ITEM.match(line)):
                self.paragraph(path, held)
                held = []
            if line.strip():
                held.append((number, line))
        if held:
            self.paragraph(path, held)

    def unit(self, path, text):
        for number, line in joined(enumerate(text.split("\n"), 1)):
            match = EXEC.match(line)
            if match:
                self.command(f"{path}:{number}", match[1])


def check_flags(flags, docs, units):
    """docs maps a Markdown path to its text, units a systemd unit's."""
    checker = FlagChecker(flags)
    for path, text in docs.items():
        checker.markdown(path, without_history(path, text))
    for path, text in units.items():
        checker.unit(path, text)
    return checker


def build_helper(directory):
    binary = directory / "docapi"
    subprocess.run(["go", "build", "-o", str(binary), "./scripts/docapi"], cwd=ROOT, check=True)
    return binary


def read_api(helper, source, snippets=()):
    env = dict(os.environ, GOFLAGS="-mod=readonly", GOWORK="off", CGO_ENABLED="0")
    result = subprocess.run([str(helper)], cwd=source, env=env, check=True,
                            input=json.dumps(list(snippets)).encode(), stdout=subprocess.PIPE)
    return json.loads(result.stdout)


def baseline_source(directory):
    ref = BASELINE_TAG
    if subprocess.run(["git", "rev-parse", "-q", "--verify", ref + "^{commit}"], cwd=ROOT,
                      capture_output=True).returncode:
        ref = BASELINE_COMMIT
    archive = subprocess.check_output(["git", "archive", ref], cwd=ROOT)
    with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
        tar.extractall(directory, filter="data")
    return ref


def check(api, base, docs, decls_of, internal=(), tests=()):
    """docs maps a path to its text; decls_of returns the declarations of a snippet."""
    checker = Checker(api, internal, tests)
    for path, text in docs.items():
        text = without_history(path, text)
        blocks, spans = split(text)
        for number, line in enumerate(text.split("\n"), 1):
            checker.qualified(f"{path}:{number}", line)
        for number, code in blocks:
            for decl in decls_of(code):
                checker.declaration(f"{path}:{number}", decl)
        for number, span in spans:
            snippet = snippet_for(span)
            checker.span(f"{path}:{number}", span, decls_of(snippet) if snippet else [])
        checker.field_rows(path, text)
    for name in coverage(base, api, docs.get(API_PAGE, "")):
        checker.fail(API_PAGE, f"{name} was added since {BASELINE_TAG} and is neither on this page nor in LEFT_OUT")
    return checker


def snippets_of(docs):
    out = []
    for path, text in docs.items():
        blocks, spans = split(without_history(path, text))
        out += [code for _, code in blocks]
        out += [s for s in (snippet_for(span) for _, span in spans) if s]
    return list(dict.fromkeys(out))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--list-added", action="store_true", help="print the names added since the baseline")
    args = parser.parse_args()
    docs = {p: (ROOT / p).read_text(encoding="utf-8") for p in documents(ROOT)}
    with tempfile.TemporaryDirectory(prefix="ublk-doc-api-") as temporary:
        temporary = Path(temporary)
        helper = build_helper(temporary)
        snippets = snippets_of(docs)
        head = read_api(helper, ROOT, snippets)
        base_directory = temporary / "baseline"
        base_directory.mkdir()
        ref = baseline_source(base_directory)
        base = read_api(helper, base_directory)["api"]
        flags = read_flags(temporary)
    units = {p: (ROOT / p).read_text(encoding="utf-8") for p in unit_files(ROOT)}
    declarations = dict(zip(snippets, head["decls"]))
    added = sorted(added_names(base, head["api"]))
    if args.list_added:
        print("\n".join(added))
        return 0
    checker = check(head["api"], base, docs, lambda s: declarations.get(s) or [],
                    *internal_identifiers(ROOT))
    flag_checker = check_flags(flags, docs, units)
    checker.problems += flag_checker.problems
    print(f"read {len(docs)} documents; {checker.checked['names']} name mentions, "
          f"{checker.checked['signatures']} signatures and declarations")
    print(f"{flag_checker.checked} command-line flags checked against {len(flags)} programs "
          f"and {len(units)} unit files ({', '.join(sorted(flags))})")
    print(f"not judged: the {', '.join(h.lstrip('# ') for hs in HISTORY.values() for h in hs)} release sections")
    print(f"{len(added)} exported names added since {ref}; {len(LEFT_OUT)} deliberately left out")
    for name, reason in LEFT_OUT.items():
        print(f"  left out: {name}: {reason}")
    for problem in checker.problems:
        print(problem)
    print(f"{'FAIL' if checker.problems else 'PASS'}: {len(checker.problems)} problem(s)")
    return 1 if checker.problems else 0


if __name__ == "__main__":
    sys.exit(main())
