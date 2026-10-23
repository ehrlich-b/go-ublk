#!/usr/bin/env python3
"""Conservative acceptance checks; unresolved evidence is a failure, never a skip."""
import argparse
import json
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[2]


def fail(message):
    print('INCOMPLETE: ' + message, flush=True)
    return 2


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('item', choices=['A1', 'A2', 'A3', 'A4', 'A5'])
    args = parser.parse_args()
    state = json.loads((ROOT / 'scripts/desk/source-status.json').read_text())
    if args.item == 'A1':
        tutorial = (ROOT / 'site/content/learn/one-request.md').read_text()
        for title in ['What you are building', 'Two planes and three device names',
                      'io_uring is the transport, not your storage policy', 'Queue and tag ownership',
                      'A request trace you can explain', 'Read, write, flush and FUA are different promises',
                      'Negotiate before using a feature']:
            if '## ' + title not in tutorial:
                return fail('missing lesson: ' + title)
        if len(re.findall(r'\*\*Checkpoint [1-6]\.\*\*', tutorial)) != 6 or tutorial.count('**Answer.**') != 6:
            return fail('six checkpoint/answer pairs required')
        for source in ['docs.kernel.org/6.12/block/blk-mq.html', 'docs.kernel.org/6.12/block/ublk.html',
                       'docs.kernel.org/block/writeback_cache_control.html',
                       'torvalds/linux/blob/v6.12/include/uapi/linux/ublk_cmd.h',
                       'torvalds/linux/blob/v6.12/drivers/block/ublk_drv.c']:
            if source not in tutorial:
                return fail('missing primary source: ' + source)
        print('Lesson coverage, worked request trace and six answer pairs present.', flush=True)
        print('Executing the existing file offset/read/write/flush oracle; no kernel trace is claimed.', flush=True)
        return subprocess.call(['nice', '-n', '10', 'go', 'test', '-p', '2', '-count=1', '-v',
                                '-run', '^(TestLoopRoundTrip|TestFlush|TestCloseSyncsDataToDisk|TestSyncWritesO_DSYNC)$',
                                './examples/ublk-loop'], cwd=ROOT)
    if args.item == 'A2':
        for name in ['go-ublk/pitch.md', 'lib-ublk/pitch.md']:
            text = (ROOT / 'site/content' / name).read_text()
            if len(text.split()) < 450:
                return fail('pitch lacks substantial context: ' + name)
        if not state['lib_ublk_canonical_repository'] or not state['lib_ublk_source_revision'] or not state['lib_ublk_compiled_integration']:
            return fail('lib-ublk canonical headers/source and real compiled integration are unavailable; conditional pitch only')
        return fail('lib-ublk source verification checker must be implemented against the actual source')
    if args.item == 'A3':
        for name in ['go-ublk/source-installation.md', 'go-ublk/contracts.md', 'go-ublk/source-compatibility.md',
                     'go-ublk/source-operations.md', 'go-ublk/source-migration.md', 'go-ublk/performance.md',
                     'lib-ublk/installation.md', 'lib-ublk/contracts.md', 'lib-ublk/compatibility.md',
                     'lib-ublk/diagnostics.md', 'lib-ublk/migration.md', 'lib-ublk/benchmarks.md']:
            if not (ROOT / 'site/content' / name).is_file():
                return fail('missing guide page: ' + name)
        return fail('go-ublk revisioned guides present; lib-ublk version/contracts remain unresolved')
    if args.item == 'A4':
        return subprocess.call(['nice', '-n', '10', 'make', 'desk-tutorial-check'], cwd=ROOT)
    if args.item == 'A5':
        if not state['guest_transcript'] or not state['independent_receipt'] or not state['lib_ublk_source_revision']:
            return fail('no end-to-end guest transcript, normal independent receipt or canonical lib-ublk source')
        return fail('receipt validation needs implementation for the actual evidence format')
    return 2


if __name__ == '__main__':
    sys.exit(main())
