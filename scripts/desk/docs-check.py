#!/usr/bin/env python3
"""Execute audited offline documentation examples; retain explicit kernel/source gaps."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]
EXAMPLES = ['ublk-chown', 'ublk-loop', 'ublk-mem', 'ublk-snapshot']
MANIFEST = 'scripts/desk/examples.json'


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def sha(source):
    return hashlib.sha256(source.encode()).hexdigest()


def fences(root):
    """All tracked Markdown, including non-site documentation; reject unfinished fences."""
    if (root / '.git').exists():
        names = subprocess.check_output(['git', 'ls-files', '--cached', '--others', '--exclude-standard', '-z', '--', '*.md'], cwd=root).decode().split('\0')
        pages = [root / p for p in names if p]
    else:  # Small, external fixtures use exactly the same parser.
        pages = sorted(root.rglob('*.md'))
    rows = []
    for page in sorted(pages):
        lines = page.read_text().splitlines(keepends=True)
        opened = None
        index = 0
        for number, line in enumerate(lines, 1):
            if opened is None:
                match = re.match(r'^ {0,3}(`{3,}|~{3,})([^\n]*)\n?$', line)
                if match:
                    index += 1
                    opened = (match[1], match[2].strip(), number)
            elif re.match(r'^ {0,3}' + re.escape(opened[0][0]) + '{' + str(len(opened[0])) + r',}\s*$', line):
                marker, language, start = opened
                source = ''.join(lines[start:number-1])
                path = page.relative_to(root).as_posix()
                rows.append(dict(id=f'{path}:{index}', file=path, line=start, end_line=number,
                                 language=language, source=source, sha256=sha(source)))
                opened = None
        if opened:
            raise RuntimeError(f'unclosed code fence: {page}:{opened[2]}')
    return rows


def inventory(root, manifest):
    rows = fences(root)
    seen = set()
    for row in rows:
        key = row['id']
        if key not in manifest:
            raise RuntimeError('unclassified code fence: ' + key)
        spec = manifest[key]
        if spec['role'] not in {'run-shell', 'run-go', 'kernel', 'guest', 'declaration', 'illustration', 'maintenance', 'network', 'host'}:
            raise RuntimeError('unknown role: ' + key)
        if spec['sha256'] != row['sha256'] or spec['language'] != row['language']:
            raise RuntimeError('source changed; re-audit example and expected result: ' + key)
        if spec['role'] in ('run-go', 'run-shell') and not any(k in spec for k in ('stdout', 'stdout_patterns', 'artifacts')):
            raise RuntimeError('runnable example needs an independent expected result: ' + key)
        if not spec.get('reason'):
            raise RuntimeError('classification needs a reason: ' + key)
        status = 'PENDING: runnable example has not been reached' if spec['role'] in ('run-go', 'run-shell') or spec.get('compile') else 'UNRUN: ' + spec['reason']
        row.update(spec, executed=False, compiled=False, status=status, commands=[])
        seen.add(key)
    if seen != set(manifest):
        raise RuntimeError('stale example classifications: ' + ', '.join(sorted(set(manifest)-seen)))
    return rows


class Runner:
    def __init__(self, root, out, env=None):
        self.root, self.out = root, out
        self.env = dict(os.environ, CGO_ENABLED='0', GOTOOLCHAIN='local', GOFLAGS='-p=2',
                        PYTHONDONTWRITEBYTECODE='1', GOPROXY='off', GOSUMDB='off', **(env or {}))
        self.env['TMPDIR'] = str(out / 'tmp')
        Path(self.env['TMPDIR']).mkdir(parents=True, exist_ok=True)
        self.env.update(HUGO_CACHEDIR=str(out / 'hugo-cache'), HUGO_RESOURCEDIR=str(out / 'resources'))
        self.commands = []

    def run(self, command, row=None, cwd=None, expect_exit=0):
        actual = ['nice', '-n', '10', *map(str, command)]
        log = self.out / f'{len(self.commands)+1:03d}.log'
        record = dict(command=actual, cwd=str(cwd or self.root), exit=None, log=str(log))
        self.commands.append(record)
        if row is not None:
            row['commands'].append(record)
        print('+ ' + shlex.join(actual), flush=True)
        with log.open('w') as stream:
            result = subprocess.run(actual, cwd=cwd or self.root, env=self.env,
                                    stdout=stream, stderr=subprocess.STDOUT, timeout=600)
        contents = log.read_text()
        record.update(exit=result.returncode, log_sha256=sha(contents))
        print(contents, end='', flush=True)
        if result.returncode != expect_exit:
            raise RuntimeError(f'command exited {result.returncode}, expected {expect_exit}; see {log}')
        return contents


def expected_output(actual, spec):
    if 'stdout' in spec and actual != spec['stdout']:
        raise RuntimeError(f'wrong expected output: wanted {spec["stdout"]!r}, got {actual!r}')
    for pattern in spec.get('stdout_patterns', []):
        if not re.search(pattern, actual, re.M):
            raise RuntimeError('wrong expected output; missing pattern: ' + pattern)


def check_artifacts(row, directory):
    kind = row.get('artifacts')
    if kind == 'compression':
        data = json.loads((directory / 'compression/report.json').read_text())
        require(data['logical_bytes'] == 32 * 1024 * 1024 and data['seed'] == 1016, 'compression logical size or seed differs')
        require([x['name'] for x in data['backends']] == ['RAM', 'Zip'], 'compression backend inventory differs')
        for backend in data['backends']:
            require([p['name'] for p in backend['phases']] == [
                'Zero', 'Repeated text', 'Seeded random', 'Partial overwrites', 'Partial discard', 'Full discard'], 'compression phase inventory differs')
            for phase in backend['phases']:
                require(phase['mismatches'] == 0 and phase['verified_bytes'] == 32 * 1024 * 1024, 'compression byte verification failed')
            require(backend['phases'][-1]['shadow_sha256'] == hashlib.sha256(bytes(32 * 1024 * 1024)).hexdigest(), 'compression final shadow differs from zero bytes')
        require(data['backends'][1]['phases'][-1]['allocated_payload_bytes'] == 0, 'compression retained allocated payload after discard')
        require((directory / 'compression/index.html').stat().st_size > 1000, 'compression HTML artifact missing or too small')
    elif kind == 'snapshots':
        data = json.loads((directory / 'snapshots/receipt.json').read_text())
        require([[b['index'] for b in d['blocks']] for d in data['comparisons']] == [
            [7, 8, 128, 2048], [1024, 1025, 2048], [7, 8, 128, 1024, 1025, 2048]], 'snapshot changed block indexes differ')
        require(data['after_all_views_closed']['distinct_allocated_page_payload_bytes'] == 0, 'snapshot payload retained after closing all views')
        require(data['after_all_views_closed']['live_views'] == 0, 'snapshot live views retained after close')
        require((directory / 'snapshots/diff.html').stat().st_size > 1000, 'snapshot HTML artifact missing or too small')
    elif kind == 'site':
        require((directory / 'site/learn/one-request/index.html').is_file(), 'site lesson HTML artifact missing')
    row['oracle'] = 'PASS: expected stdout' + (f' and independent {kind} receipt assertions' if kind else '')


def execute_example(row, runner):
    if row['role'] not in ('run-go', 'run-shell') and not row.get('compile'):
        return
    directory = runner.out / 'snippets' / str(len(list((runner.out / 'snippets').iterdir())))
    directory.mkdir()
    if row['role'] == 'run-go' or row.get('compile'):
        source = row['source']
        if row.get('harness'):
            template = (runner.root / row['harness']).read_text()
            row['harness_sha256'] = sha(template)
            source = template.replace('// DOCS_SNIPPET', source)
        path = directory / 'main.go'
        path.write_text(source)
        row['extracted_source'] = str(path)
        runner.run(['go', 'build', '-p', '2', '-o', directory / 'example', path], row)
        row['compiled'] = True
        if row['role'] == 'run-go':
            actual = runner.run([directory / 'example'], row)
            row['executed'] = True
            expected_output(actual, row)
            check_artifacts(row, directory)
            row['status'] = 'PASS: compiled and executed with offline harness'
        else:
            row['status'] = 'UNRUN kernel entry point; compilation passed'
    elif row['role'] == 'run-shell':
        path = directory / 'example.sh'
        path.write_text(row['source'])
        row['extracted_source'] = str(path)
        runner.env.update(DOCS_EXAMPLE_OUT=str(directory), DOCS_SOURCE=str(runner.root))
        cwd = runner.root
        if row.get('git_context'):
            key = row['git_context']
            require(isinstance(key, str) and re.fullmatch(r'[a-z0-9-]+', key),
                    'invalid example Git context')
            cwd = runner.out / 'git-contexts' / key / 'source'
            head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=runner.root).decode().strip()
            if not cwd.exists():
                cwd.parent.mkdir(parents=True, exist_ok=True)
                runner.run(['git', 'clone', '--quiet', '--no-hardlinks', '--no-checkout',
                            runner.root, cwd], row)
                runner.run(['git', '-C', cwd, 'checkout', '--quiet', '--detach', head], row)
            actual = runner.run(['git', '-C', cwd, 'rev-parse', 'HEAD'], row).strip()
            require(actual == head, 'example Git context differs from committed source')
        if row.get('scratch_checkout'):
            cwd = directory / 'checkout'
            cwd.mkdir()
            names = subprocess.check_output(['git', 'ls-files', '-z'], cwd=runner.root).decode().split('\0')
            for name in filter(None, names):
                target = cwd / name
                target.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(runner.root / name, target)
        actual = runner.run(['bash', '-euo', 'pipefail', path], row, cwd=cwd)
        row['executed'] = True
        expected_output(actual, row)
        check_artifacts(row, directory)
        row.update(executed=True, status='PASS: executed shell and checked expected results')


def execute_examples(rows, runner):
    for row in rows:
        try:
            execute_example(row, runner)
        except (OSError, RuntimeError, AssertionError, ValueError, subprocess.SubprocessError) as exc:
            row['status'] = 'FAIL: ' + str(exc)
            for pending in rows:
                if pending['status'].startswith('PENDING:'):
                    pending['status'] = 'BLOCKED: earlier example failed: ' + row['id']
            raise


def build_site(runner, hugo, source=None, destination=None):
    destination = destination or runner.out / 'site'
    runner.run([hugo, '--source', source or runner.root / 'site', '--destination', destination,
                '--noBuildLock', '--minify', '--panicOnWarning'])
    return runner.run(['python3', runner.root / 'site/check-links.py', destination])


def check_lesson(root, runner, rows):
    text = (root / 'site/content/learn/one-request.md').read_text()
    require(len(re.findall(r'\*\*Checkpoint [1-6]\.\*\*', text)) == 6, 'lesson must retain six checkpoints')
    require(text.count('**Answer.**') == 6, 'lesson must retain six answers')
    for marker in ['WRITE, sector 16, 8 sectors', 'WriteAt(data, 8192)', 'FLUSH', 'READ', 'STOP']:
        require(marker in text, 'missing worked read/write/flush trace: ' + marker)
    runner.run(['python3', 'scripts/desk/acceptance.py', 'A1'])
    (runner.out / 'learner-walkthrough.json').write_text(json.dumps({
        'lesson_sha256': sha(text), 'answered_checkpoints': 6,
        'checkpoints_and_answers': re.findall(r'(\*\*Checkpoint [1-6]\.\*\*.*?\*\*Answer\.\*\*.*?)(?=\n## |\n\*\*Checkpoint |\nContinue with|\Z)', text, re.S),
        'worked_trace': text.split('## A request trace you can explain', 1)[1].split('## Read, write, flush', 1)[0].strip(),
        'execution_evidence': [{k: row[k] for k in ('id', 'sha256', 'status', 'commands')}
                               for row in rows if row['id'].startswith('site/content/learn/walkthrough.md:')
                               or row['id'] == 'site/content/go-ublk/backends.md:6'],
        'protocol_trace': 'worked explanation; kernel steps UNRUN',
        'backend_trace': 'file and RAM harnesses execute write/read/flush with independent bytes',
        'walkthrough_examples': ['site/content/learn/walkthrough.md:' + str(i) for i in range(1, 5)]}, indent=2)+'\n')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--scope', choices=['full', 'go-ublk'], default='full')
    parser.add_argument('--output', required=True)
    parser.add_argument('--hugo', default='hugo')
    args = parser.parse_args()
    output = Path(args.output).resolve()
    if output == ROOT or ROOT in output.parents:
        parser.error('output must be outside the source checkout')
    output.mkdir(parents=True, exist_ok=True)
    out = Path(tempfile.mkdtemp(prefix='docs-', dir=output))
    print('Documentation artifacts: ' + str(out), flush=True)
    report = dict(scope=args.scope, status='FAIL', head=subprocess.check_output(
        ['git', 'rev-parse', 'HEAD'], cwd=ROOT).decode().strip(), examples=[])
    runner = Runner(ROOT, out)
    try:
        manifest = json.loads((ROOT / MANIFEST).read_text())
        report['examples'] = inventory(ROOT, manifest)
        lock = json.loads((ROOT / 'scripts/desk/toolchain.json').read_text())
        version = runner.run(['go', 'version'])
        require(version.split()[2] == lock['go'], 'Go differs from toolchain.json')
        require(sys.version.split()[0] == lock['python'], 'Python differs from toolchain.json')
        hugo = shutil.which(args.hugo)
        if not hugo:
            raise RuntimeError('pinned Hugo required; use --hugo /path/to/hugo')
        hugo = str(Path(hugo).resolve())
        runner.env['HUGO'] = hugo
        hv = runner.run([hugo, 'version'])
        require(re.search(r'\bv' + re.escape(lock['hugo']) + r'(?:[-+\s]|$)', hv), 'Hugo differs from lock')
        gomod = (ROOT / 'go.mod').read_text()
        require(f'module {lock["module"]}' in gomod and f'golang.org/x/sys {lock["x_sys"]}' in gomod, 'module dependencies differ from toolchain.json')
        runner.run(['go', 'mod', 'verify'])
        (out / 'bin').mkdir()
        (out / 'snippets').mkdir()
        actual = sorted(p.name for p in (ROOT / 'examples').iterdir() if p.is_dir() and any(p.glob('*.go')))
        require(actual == sorted(EXAMPLES + ['create-context']), 'shipped example inventory changed')
        for name in EXAMPLES:
            runner.run(['go', 'build', '-p', '2', '-trimpath', '-o', out / 'bin' / name, './examples/' + name])
        execute_examples(report['examples'], runner)
        build_site(runner, hugo)
        check_lesson(ROOT, runner, report['examples'])
        if args.scope == 'full':
            # Full acceptance and the guest check keep their original nonzero verdicts.
            for item in ['A2', 'A3', 'A4', 'A5']:
                runner.run(['python3', 'scripts/desk/acceptance.py', item], expect_exit=2)
            raise RuntimeError('INCOMPLETE: canonical lib-ublk source, guest transcript and independent receipt missing')
        report['status'] = 'PASS'
        print('PASS: go-ublk offline scope; full project and guest journey remain INCOMPLETE.', flush=True)
    finally:
        report['commands'] = runner.commands
        clean = [{k: v for k, v in row.items() if k != 'source'} for row in report['examples']]
        report['examples'] = clean
        (out / 'report.json').write_text(json.dumps(report, indent=2)+'\n')
        (out / 'snippet-inventory.json').write_text(json.dumps(clean, indent=2)+'\n')
        (output / 'LATEST').write_text(str(out)+'\n')


if __name__ == '__main__':
    try:
        main()
    except (OSError, RuntimeError, AssertionError, ValueError, subprocess.SubprocessError) as exc:
        print('docs-check: ' + str(exc), file=sys.stderr)
        sys.exit(1)
