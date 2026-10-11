#!/usr/bin/env python3
"""Freeze local-only candidate checks and native build provenance, serially."""
import argparse
from collections import Counter
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import time

ROOT = Path(__file__).resolve().parents[1]


def git(*args):
    return subprocess.check_output(['git', *args], cwd=ROOT, text=True).strip()


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def run_gate(command):
    process = subprocess.Popen(['nice', '-n', '15', *command], cwd=ROOT,
                               stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                               text=True, start_new_session=True)
    try:
        log, _ = process.communicate(timeout=900)
        return log, process.returncode
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGTERM)
        try:
            log, _ = process.communicate(timeout=10)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            log, _ = process.communicate(timeout=10)
        return log, 124


def results(log):
    events = [json.loads(line) for line in log.splitlines() if line.startswith('{')]
    tests = [e for e in events if e.get('Test') and e.get('Action') in ('pass', 'skip', 'fail')]
    counts = Counter(e['Action'] for e in tests)
    no_tests = sorted({e['Package'] for e in events if '[no test files]' in e.get('Output', '')})
    active, zero_runs = {}, []
    for event in events:
        package, action = event.get('Package'), event.get('Action')
        if action == 'start':
            active[package] = {'runs': 0, 'compile_only': False}
        if package not in active:
            continue
        if action == 'run' and event.get('Test'):
            active[package]['runs'] += 1
        if '[no test files]' in event.get('Output', ''):
            active[package]['compile_only'] = True
        if action in ('pass', 'fail') and not event.get('Test'):
            finished = active.pop(package)
            if not finished['runs'] and not finished['compile_only']:
                zero_runs.append(package)
    fuzz = {}
    for event in events:
        match = re.search(r'fuzz: elapsed: .*execs: (\d+)', event.get('Output', ''))
        if match:
            fuzz[event.get('Test', event['Package'])] = int(match[1])
    return {'test_rows': dict(counts), 'packages_without_tests': no_tests,
            'zero_test_runs': zero_runs, 'fuzz_executions': fuzz}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--output', type=Path, default=ROOT / '.scratch/local-candidate')
    parser.add_argument('--reuse-fuzz-from', type=Path)
    args = parser.parse_args()
    output = args.output.resolve()
    assert output.is_relative_to(ROOT / '.scratch'), 'output must be clone-private scratch'
    assert not output.exists(), 'preserve prior receipts: choose a new output'
    assert git('status', '--porcelain') == '', 'freeze a clean committed candidate'
    for key, value in {'GOTOOLCHAIN': 'local', 'GOPROXY': 'off', 'GOSUMDB': 'off',
                       'GOTELEMETRY': 'off', 'GOMAXPROCS': '2', 'GOFLAGS': '-p=2'}.items():
        assert os.environ.get(key) == value, (key, 'private offline environment required')
    for key in ['GOCACHE', 'GOMODCACHE', 'GOPATH', 'GOTMPDIR', 'TMPDIR']:
        path = Path(os.environ[key]).resolve()
        assert path.is_relative_to(ROOT / '.scratch'), (key, 'cache/output outside private scratch')
    output.mkdir(parents=True)
    source = {'sha': git('rev-parse', 'HEAD'), 'tree': git('rev-parse', 'HEAD^{tree}'),
              'go': subprocess.check_output(['go', 'version'], text=True).strip(),
              'host': subprocess.check_output(['uname', '-a'], text=True).strip()}
    reusable = {}
    if args.reuse_fuzz_from:
        previous = args.reuse_fuzz_from.resolve()
        assert previous.is_relative_to(ROOT / '.scratch')
        prior = json.loads((previous / 'receipt.json').read_text())
        inventory = json.loads((previous / 'source-inventory.json').read_text())
        assert digest(previous / 'source-inventory.json') == prior['source_inventory_sha256']
        inputs = {name for name in git('ls-files', '-z').split('\0')
                  if name.startswith('internal/') or name in ('go.mod', 'go.sum')}
        old_inputs = {name for name in inventory
                      if name.startswith('internal/') or name in ('go.mod', 'go.sum')}
        assert inputs == old_inputs and all(digest(ROOT / name) == inventory[name] for name in inputs)
        assert source['go'] == prior['source']['go'], 'fuzz toolchain changed'
        for row in prior['gates']:
            if row['name'] in ('safety-fuzz', 'uapi-engine-fuzz'):
                assert row['status'] == 'PASS' and digest(Path(row['log'])) == row['log_sha256']
                reusable[row['name']] = dict(row, execution='reused identical internal/module source and toolchain',
                                            tested_sha=prior['source']['sha'], fresh_execution=False)
        assert len(reusable) == 2
    gates = [
        ('pending-control-model', ['make', '-j1', 'test-pending-control-model', 'GOTEST=go test -json'], True),
        ('dispatch-portable', ['make', '-j1', 'test-dispatch-portable', 'GOTEST=go test -json -count=1'], True),
        ('dispatch-linux-build-vet', ['make', '-j1', 'check-dispatch-linux'], False),
        ('completion-validation', ['go', 'test', '-p', '2', '-json', '-count=1', './internal/completion', './internal/validation'], True),
        ('vet', ['go', 'vet', '-p', '2', './...'], False),
        ('no-device-unit', ['make', '-j1', 'test-v03-no-device'], True),
        ('no-device-race', ['make', '-j1', 'test-v03-no-device-race'], True),
        ('safety-fuzz', ['make', '-j1', 'test-v03-safety-fuzz', 'FUZZ_TIME=15s', 'GOTEST=go test -json'], True),
        ('uapi-engine-fuzz', ['make', '-j1', 'test-uapi-fuzz', 'FUZZ_TIME=15s', 'GOTEST=go test -json'], True),
        ('native-artifacts', ['make', '-j1', 'lifecycle-acceptance-binaries', 'DISPATCH_VM_DIR=' + str(output / 'bin')], False),
        ('diff-check', ['git', 'diff', '--check'], False),
    ]
    report = {'scope': 'local userspace models/files; compile native artifacts without execution',
              'source': source, 'gates': [], 'native_ring_required_unrun':
              (ROOT / 'scripts/v03-native-ring-tests.txt').read_text().splitlines(),
              'binaries': {}, 'required_unrun': [
                  'exact-candidate six-kernel/full-distro ublk and mounted lifecycle acceptance',
                  'native-ring 40-test inventory: io_uring_setup denied with EPERM on this host',
                  'Go 1.25 declared minimum: no staged toolchain', 'native arm64: no staged host',
                  'quiet matched performance: no prepared quiet guest/reference artifacts',
                  'systemd shutdown/upgrade: requires outside-worker guest',
                  'native late activation/DELETE cancellation/held-handler fault injection: no instrumented guest',
                  '../ublk-release/SECOND-OPINION.md: not staged'], 'release': 'HOLD'}
    for name, command, test_gate in gates:
        if name in reusable:
            report['gates'].append(reusable[name])
            print(name, 'PASS (prior execution; all internal/module inputs and Go version unchanged)', flush=True)
            continue
        start = time.monotonic()
        log, code = run_gate(command)
        logfile = output / (name + '.log')
        logfile.write_text(log)
        measured = results(log) if test_gate else {}
        meaningful = not test_gate or (measured['test_rows'].get('pass', 0) > 0 and
                                        not measured['test_rows'].get('skip', 0) and not measured['zero_test_runs'])
        if 'fuzz' in name:
            meaningful = meaningful and all(n > 0 for n in measured['fuzz_executions'].values())
            meaningful = meaningful and len(measured['fuzz_executions']) == (3 if name == 'safety-fuzz' else 5)
        row = {'name': name, 'command': command, 'exit': code,
               'elapsed_seconds': round(time.monotonic() - start, 3),
               'status': 'PASS' if code == 0 and meaningful else 'FAIL',
               'log': str(logfile), 'log_sha256': digest(logfile), **measured}
        report['gates'].append(row)
        (output / 'receipt.json').write_text(json.dumps(report, indent=2) + '\n')
        print(name, row['status'], measured, flush=True)
    for binary in sorted((output / 'bin').glob('*')):
        if binary.name == 'SHA256SUMS':
            continue
        report['binaries'][binary.name] = {'sha256': digest(binary), 'size': binary.stat().st_size}
        info = subprocess.check_output(['go', 'version', '-m', str(binary)], text=True)
        (output / 'bin' / (binary.name + '.buildinfo.txt')).write_text(info)
    source_files = [name for name in git('ls-files', '-z').split('\0') if name]
    inventory = {name: digest(ROOT / name) for name in source_files}
    (output / 'source-inventory.json').write_text(json.dumps(inventory, sort_keys=True, indent=2) + '\n')
    report['source_inventory_sha256'] = digest(output / 'source-inventory.json')
    assert source['sha'] == git('rev-parse', 'HEAD') and git('status', '--porcelain') == ''
    (output / 'receipt.json').write_text(json.dumps(report, indent=2) + '\n')
    failed = [row['name'] for row in report['gates'] if row['status'] != 'PASS']
    raise SystemExit(1 if failed else 0)


if __name__ == '__main__':
    main()
