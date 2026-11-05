#!/usr/bin/env python3
"""Check shell examples against complete lines in the pinned example source."""
from pathlib import Path
import hashlib
import re

ROOT = Path(__file__).resolve().parent.parent
SHELL_FENCE = re.compile(r'^```(?:sh|bash|shell)\s*\n(.*?)^```\s*$', re.M | re.S)


def check_examples(page, examples):
    source_lines = examples.splitlines()
    for block in SHELL_FENCE.findall(page.read_text()):
        lines = block.strip().splitlines()
        if not lines or not any(source_lines[i:i + len(lines)] == lines
                                for i in range(len(source_lines))):
            raise ValueError(f'{page}: command not found in pinned examples: {block.strip()}')


# examples/README.md from lib-ublk revision 6979ffb90f22aaf16d6d52b93adfdc48e5512d41.
# Refresh from that revision (and update the digest) when the site's source pin changes.
FIXTURE = ROOT / 'site/fixtures/lib-ublk-examples-6979ffb.md'
FIXTURE_SHA256 = '74483192b58db45a5adc0763e98f38096fbfdb46f0232c87c8b1ad98cc19b9cd'


def load_examples(path):
    data = path.read_bytes()
    if hashlib.sha256(data).hexdigest() != FIXTURE_SHA256:
        raise ValueError(f'{path}: pinned examples digest mismatch')
    return data.decode('utf-8')


def main():
    try:
        examples = load_examples(FIXTURE)
    except ValueError as error:
        raise SystemExit(str(error)) from error
    for page in (ROOT / 'site/content/lib-ublk').glob('*.md'):
        try:
            check_examples(page, examples)
        except ValueError as error:
            raise SystemExit(str(error)) from error
    print('lib-ublk shell examples match pinned source')


if __name__ == '__main__':
    main()
