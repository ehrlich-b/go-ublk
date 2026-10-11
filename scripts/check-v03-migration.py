#!/usr/bin/env python3
"""Rehearse public migration against committed v0.2.0 and the candidate.

Only compiler/in-process no-device results are produced. The historical tree
is exported from Git objects into immutable private scratch, never checked out
on another branch or read from a sibling's live working tree.
"""
import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
HISTORY = 'e4e39b07522919fbe2ba11bb594c9c05e998ae24'


def git(*args):
    return subprocess.check_output(['git', *args], cwd=ROOT, text=True).strip()


def module(source, fixture, output):
    work = Path(tempfile.mkdtemp(prefix=fixture + '-', dir=output))
    (work / 'go.mod').write_text('module example.invalid/migration\n\ngo 1.25\n'
                               'require github.com/ehrlich-b/go-ublk v0.0.0\n'
                               'replace github.com/ehrlich-b/go-ublk => ' + str(source) + '\n')
    shutil.copyfile(source / 'go.sum', work / 'go.sum')
    return work


def compile_probe(source, fixture, output, text=None, expect=True):
    work = module(source, fixture, output)
    if text is None:
        shutil.copyfile(ROOT / 'testdata/v03-consumers/checked/consumer_test.go', work / 'consumer_test.go')
        command = ['go', 'test', '-mod=mod', '-vet=off', '-c', '-o', str(work / 'consumer.test'), './...']
    else:
        (work / 'literal.go').write_text(text)
        command = ['go', 'build', '-mod=mod', './...']
    run = subprocess.run(command, cwd=work, capture_output=True, text=True, timeout=90)
    log = work / 'compiler.log'
    log.write_text(run.stdout + run.stderr)
    assert (run.returncode == 0) == expect, (fixture, run.stdout, run.stderr)
    if not expect:
        markers = ['too few values in struct literal',
                   'cannot use false (untyped bool constant) as ublk.RecoveryMode'] if text else [
                       'undefined: ublk.RequestHandle', 'undefined: ublk.WriteZeroesNoUnmapBackend']
        assert any(marker in run.stderr for marker in markers), 'reject must be an API diagnostic, not a prerequisite failure'
    return {'fixture': fixture, 'source': str(source), 'expected_compilation': expect,
            'observed_exit': run.returncode, 'status': 'PASS', 'command': command,
            'log': str(log), 'log_sha256': hashlib.sha256(log.read_bytes()).hexdigest(),
            'qualification': 'compiler only; no binary execution'}


def historical_literal(source):
    body = (source / 'backend.go').read_text().split('type DeviceParams struct {', 1)[1].split('\n}', 1)[0]
    values, fields = [], []
    for line in body.splitlines():
        line = line.split('//', 1)[0].strip()
        if not line:
            continue
        name, kind = line.split(None, 1)
        fields.append({'name': name, 'type': kind})
        if kind in ('Backend', 'Handler') or kind.startswith(('*', '[]')):
            value = 'nil'
        elif kind == 'bool':
            value = 'false'
        elif kind == 'string':
            value = '""'
        elif kind == 'ZonedParams':
            value = 'ublk.ZonedParams{}'
        else:
            assert kind in ('int', 'int32', 'int64', 'uint16', 'uint32', 'uint64', 'RecoveryMode'), kind
            value = '0'
        values.append('\t' + value + ', // ' + name)
    assert 'Dispatch' not in [field['name'] for field in fields]
    literal = 'package consumer\n\nimport "github.com/ehrlich-b/go-ublk"\n\nvar _ = ublk.DeviceParams{\n' + '\n'.join(values) + '\n}\n'
    return literal, fields


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--output', type=Path, default=ROOT / '.scratch/migration')
    args = parser.parse_args()
    output = args.output.resolve()
    assert output.is_relative_to(ROOT / '.scratch') and not output.exists()
    assert os.environ.get('GOPROXY') == 'off' and os.environ.get('GOTOOLCHAIN') == 'local'
    output.mkdir(parents=True)
    snapshot = output / 'v0.2.0-source'
    snapshot.mkdir()
    archive = subprocess.check_output(['git', 'archive', '--format=tar', HISTORY], cwd=ROOT)
    with tarfile.open(fileobj=io.BytesIO(archive)) as source:
        source.extractall(snapshot, filter='data')
    preserved = {str(p.relative_to(snapshot)): hashlib.sha256(p.read_bytes()).hexdigest()
                 for p in sorted(snapshot.rglob('*')) if p.is_file()}
    for label, source, extra in [('historical-v020', snapshot, ['--legacy-only']), ('candidate', ROOT, [])]:
        subprocess.run(['python3', str(ROOT / 'scripts/check-v03-consumers.py'), '--source', str(source),
                        '--output', str(output / 'consumers'), '--label', label, *extra], check=True, timeout=180)
    literal, fields = historical_literal(snapshot)
    (output / 'historical-unkeyed.go').write_text(literal)
    rows = [compile_probe(snapshot, 'historical-unkeyed', output, literal),
            compile_probe(ROOT, 'candidate-rejects-historical-unkeyed', output, literal, False),
            compile_probe(snapshot, 'historical-lacks-additive-checked-api', output, expect=False)]
    after = {str(p.relative_to(snapshot)): hashlib.sha256(p.read_bytes()).hexdigest()
             for p in sorted(snapshot.rglob('*')) if p.is_file()}
    assert after == preserved, 'historical committed source changed during rehearsal'
    report = {'historical_sha': HISTORY, 'historical_tree': git('rev-parse', HISTORY + '^{tree}'),
              'candidate_sha': git('rev-parse', 'HEAD'), 'candidate_tree': git('rev-parse', 'HEAD^{tree}'),
              'go': subprocess.check_output(['go', 'version'], text=True).strip(),
              'status': 'PASS', 'historical_unkeyed_fields': fields, 'compiler_probes': rows,
              'runtime_qualification': 'REQUIRED-UNRUN: no ublk/kernel/mounted/durability execution',
              'historical_source_sha256': preserved}
    (output / 'receipt.json').write_text(json.dumps(report, sort_keys=True, indent=2) + '\n')
    print('PASS migration: legacy keyed API on both revisions, candidate checked API, historical unkeyed accepted then rejected; runtime qualification REQUIRED-UNRUN')


if __name__ == '__main__':
    main()
