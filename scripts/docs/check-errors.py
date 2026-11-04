#!/usr/bin/env python3
"""Check or regenerate the error reference from the executable cases."""
import os
from pathlib import Path
import subprocess
import sys

root = Path(__file__).resolve().parents[2]
env = dict(os.environ, ERROR_REFERENCE_TABLE="1")
result = subprocess.run(["go", "test", "-p", "2", "-count=1", "-run", "^TestErrorReference$", "-v", "."], cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=True)
start, end = b"REFERENCE_TABLE_BEGIN\n", b"REFERENCE_TABLE_END\n"
output = result.stdout
if output.count(start) != 1 or output.count(end) != 1:
    sys.exit("expected exactly one generated table")
table = output.split(start, 1)[1].split(end, 1)[0]
path = root / "docs/ERRORS.md"
doc = path.read_bytes()
opening, closing = b"<!-- error-reference:start -->\n", b"<!-- error-reference:end -->"
if doc.count(opening) != 1 or doc.count(closing) != 1:
    sys.exit("expected exactly one pair of table markers")
before, rest = doc.split(opening, 1)
old, after = rest.split(closing, 1)
if sys.argv[1:] == ["--write"]:
    path.write_bytes(before + opening + table + closing + after)
elif sys.argv[1:]:
    sys.exit("usage: check-errors.py [--write]")
elif old != table:
    sys.exit("error reference differs; run python3 scripts/docs/check-errors.py --write")
else:
    print("error reference matches checked cases")
