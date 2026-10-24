#!/usr/bin/env python3
"""Offline, commit-bound go-ublk distribution adapter. Never publishes."""
import argparse
import datetime
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[2]
MODULE = 'github.com/ehrlich-b/go-ublk'
DOCS = ['docs/release/CANDIDATE.md', 'site/content/go-ublk/releases.md',
        'site/content/go-ublk/lifecycle.md', 'site/content/go-ublk/performance.md',
        'site/content/go-ublk/deployment.md', 'site/content/guide/kernel-bugs.md',
        'test/matrix/distros.tsv', 'test/matrix/README.md',
        'test/matrix/results/README.md', 'test/matrix/results/matrix.json',
        'test/matrix/results/runs-detail.json', 'test/matrix/results/kernels.json',
        'go.mod', 'go.sum', 'LICENSE']
BLOCKERS = {
    'kernel': 'Final-SHA full mainline/distribution matrix not executed; disposable guests required.',
    'lifecycle': 'Accepted final-SHA systemd crash/upgrade lifecycle packet not supplied.',
    'benchmark': 'Accepted final-SHA benchmark packet not supplied; no performance claim.',
    'endpoint': 'Owned endpoint and its dl-core/dl-deps qualification not supplied; local rehearsal only.',
}


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def git(*args):
    return subprocess.check_output(['git', '-C', str(ROOT), *args]).decode().strip()


def clean_head():
    if git('status', '--porcelain', '--untracked-files=all'):
        raise ValueError('candidate must be committed and clean')
    return git('rev-parse', 'HEAD')


def outside(path):
    path = path.resolve()
    if path == ROOT or ROOT in path.parents:
        raise ValueError('output must be outside the checkout')
    return path


def environment(base, proxy):
    # Do not inherit user Go settings, credentials, workspace or proxy bypasses.
    env = os.environ.copy()
    env.update(GOENV='off', GOTOOLCHAIN='local', GOWORK='off', GOFLAGS='-p=2',
               GOPROXY=proxy.resolve().as_uri(), GOSUMDB='off', GOPRIVATE='',
               GONOPROXY='none', GONOSUMDB='none', GOVCS='*:off',
               GOMODCACHE=str(base / 'modcache'), GOCACHE=str(base / 'buildcache'),
               GOPATH=str(base / 'gopath'), GOBIN=str(base / 'installed'),
               CGO_ENABLED='0', GOOS='linux', GOARCH='amd64',
               GOTMPDIR=str(base / 'tmp'), TMPDIR=str(base / 'tmp'), GOTELEMETRY='off')
    for name in ['modcache', 'buildcache', 'gopath', 'installed', 'tmp']:
        (base / name).mkdir(parents=True, exist_ok=False)
    return env


def run(args, cwd, env, log):
    with log.open('ab') as output:
        output.write((json.dumps({'argv': args, 'cwd': str(cwd)}) + '\n').encode())
        output.flush()
        result = subprocess.run(['nice', '-n', '10', *map(str, args)], cwd=cwd,
                                env=env, stdout=output, stderr=subprocess.STDOUT)
        output.write((json.dumps({'exit_code': result.returncode}) + '\n').encode())
    if result.returncode:
        raise ValueError(f'command failed ({result.returncode}); retained log: {log}')


def tar_bytes(files):
    stream = io.BytesIO()
    with gzip.GzipFile(fileobj=stream, mode='wb', mtime=0, filename='') as gz:
        with tarfile.open(fileobj=gz, mode='w') as tar:
            for name, data, mode in sorted(files):
                item = tarfile.TarInfo(name)
                item.size, item.mode, item.mtime = len(data), mode, 0
                tar.addfile(item, io.BytesIO(data))
    return stream.getvalue()


def seal(packet):
    paths = sorted(p for p in packet.rglob('*') if p.is_file()
                   and p.name != 'SHA256SUMS' and 'work' not in p.relative_to(packet).parts)
    with (packet / 'SHA256SUMS').open('x') as f:
        for p in paths:
            f.write(f'{digest(p)}  {p.relative_to(packet).as_posix()}\n')


def stage(args):
    head = clean_head()
    packet = outside(Path(args.out))
    core = Path(args.core).resolve(strict=True)
    deps = Path(args.deps).resolve(strict=True)
    packet.mkdir(parents=True, exist_ok=False)
    (packet / 'logs').mkdir()
    timestamp = git('show', '-s', '--format=%ct', head)
    date = datetime.datetime.fromtimestamp(int(timestamp), datetime.timezone.utc)
    version = 'v0.0.0-' + date.strftime('%Y%m%d%H%M%S') + '-' + head[:12]
    metadata = {'schema': 1, 'head': head, 'version': version, 'module': MODULE,
                'core': str(core), 'core_sha256': digest(core),
                'deps_input': str(deps), 'blockers': BLOCKERS,
                'qualification': 'blocked', 'endpoint': 'blocked',
                'release_check': 'separate commit-bound execution record required', 'rehearsal': 'pending',
                'target': 'linux/amd64', 'dependency': 'golang.org/x/sys@v0.28.0'}
    write_json(packet / 'packet.json', metadata)
    proxy = packet / 'proxy'
    depdest = proxy / 'golang.org/x/sys/@v'
    depdest.mkdir(parents=True)
    provenance = []
    for suffix in ['mod', 'info', 'zip']:
        source = deps / 'golang.org/x/sys/@v' / ('v0.28.0.' + suffix)
        target = depdest / source.name
        shutil.copyfile(source, target)
        provenance.append({'input': str(source), 'sha256': digest(target)})
    write_json(packet / 'dependency-inputs.json', provenance)
    (depdest / 'list').write_text('v0.28.0\n')
    tree = subprocess.check_output(['git', '-C', str(ROOT), 'archive', head])
    files = []
    with tarfile.open(fileobj=io.BytesIO(tree)) as archive:
        for item in archive:
            if item.isdir():
                continue
            if not item.isfile():
                raise ValueError('only regular source files supported: ' + item.name)
            files.append((item.name, archive.extractfile(item).read(), item.mode))
    (packet / 'source.tar.gz').write_bytes(tar_bytes(
        [('go-ublk-' + head + '/' + n, b, m) for n, b, m in files]))
    moddest = proxy / MODULE / '@v'
    moddest.mkdir(parents=True)
    with zipfile.ZipFile(moddest / (version + '.zip'), 'x', zipfile.ZIP_DEFLATED) as z:
        for name, data, mode in sorted(files):
            info = zipfile.ZipInfo(MODULE + '@' + version + '/' + name, (1980, 1, 1, 0, 0, 0))
            info.external_attr = mode << 16
            z.writestr(info, data, compress_type=zipfile.ZIP_DEFLATED)
    (moddest / (version + '.mod')).write_bytes(dict((n, b) for n, b, _ in files)['go.mod'])
    write_json(moddest / (version + '.info'), {'Version': version, 'Time': date.isoformat().replace('+00:00', 'Z')})
    (moddest / 'list').write_text(version + '\n')
    work = packet / 'work'
    source = work / 'source'
    source.mkdir(parents=True)
    for name, data, mode in files:
        path = source / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
        path.chmod(mode)
    for name in DOCS:
        path = packet / 'context' / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes((source / name).read_bytes())
    matrix = json.loads((source / 'test/matrix/results/matrix.json').read_text())
    details = json.loads((source / 'test/matrix/results/runs-detail.json').read_text())
    historical_heads = {row['id']: row.get('go_ublk_commit', 'unknown') for row in details}
    write_json(packet / 'historical-support.json', {
        'candidate': head, 'historical_sha': matrix['go_ublk_commit'],
        'qualification': 'blocked', 'runs': matrix['runs'], 'runs_detail': details})
    rows = ['# Candidate support table', '', f'Candidate `{head}`; all final-SHA rows pending.', '',
            '| Historical kernel ID | Kernel | Status | Historical SHA | Final candidate |',
            '|---|---|---|---|---|']
    for row in matrix['runs']:
        rows.append('| ' + ' | '.join(str(x) for x in [row['id'], row['kernel'], row['status'],
                    historical_heads.get(row['id'], 'unknown'), 'pending']) + ' |')
    (packet / 'SUPPORT.md').write_text('\n'.join(rows) + '\n')
    build_env = environment(work / 'build', proxy)
    log = packet / 'logs/artifacts.log'
    for command in [['version'], ['env', '-json'], ['mod', 'download'], ['mod', 'verify'], ['list', '-m', '-json', 'all']]:
        run([str(core), *command], source, build_env, log)
    artifacts = []
    for name in ['ublk-mem', 'ublk-loop', 'ublk-chown', 'ublk-snapshot']:
        path = work / name
        run([str(core), 'build', '-trimpath', '-buildvcs=false', '-ldflags=-buildid=',
             '-o', str(path), './examples/' + name], source, build_env, log)
        run([str(core), 'version', '-m', str(path)], source, build_env, log)
        artifacts.append((name, path.read_bytes(), 0o755))
    (packet / 'linux-amd64.tar.gz').write_bytes(tar_bytes(artifacts))
    consumer = work / 'consumer'
    consumer.mkdir()
    (consumer / 'main.go').write_bytes((source / 'scripts/release/consumer/main.go').read_bytes())
    (consumer / 'go.mod').write_text('module example.invalid/private-consumer\n\ngo 1.25\n\nrequire ' + MODULE + ' ' + version + '\n')
    consumer_env = environment(work / 'consumer-caches', proxy)
    write_json(packet / 'consumer-environment.json', {k: v for k, v in consumer_env.items()
               if k.startswith('GO') or k in ['CGO_ENABLED']})
    clog = packet / 'logs/consumer.log'
    for command in [['mod', 'tidy'], ['mod', 'verify'], ['list', '-m', '-json', 'all'],
                    ['build', '-trimpath', '-o', str(work / 'consumer.bin'), './...'],
                    ['install', '-trimpath', './...'],
                    ['version', '-m', str(work / 'consumer-caches/installed/private-consumer')]]:
        run([str(core), *command], consumer, consumer_env, clog)
    for name in ['main.go', 'go.mod', 'go.sum']:
        target = packet / 'consumer' / name
        target.parent.mkdir(exist_ok=True)
        target.write_bytes((consumer / name).read_bytes())
    (packet / 'PACKET.md').write_text(
        '# Private candidate packet\n\n' + f'Commit: `{head}`\n\nModule: `{MODULE}@{version}`\n\n'
        'Status: blocked for release. External consumer install and compilation: local rehearsal only.\n\n'
        'Source: source.tar.gz; artifacts: linux-amd64.tar.gz; integrity: SHA256SUMS.\n'
        'Toolchain and dependencies: packet.json, dependency-inputs.json, logs/artifacts.log.\n'
        'Installation: consumer/, consumer-environment.json, logs/consumer.log.\n'
        'Support and retained exceptions: SUPPORT.md, historical-support.json, context/test/matrix/.\n'
        'API migration, changelog, rollback, full qualification policy: context/docs/release/CANDIDATE.md.\n'
        'Lifecycle and performance context is historical; accepted candidate packets are absent.\n'
        'Original release-check execution is recorded separately with this commit and log digest.\n\n'
        + '\n'.join('- ' + value for value in BLOCKERS.values()) + '\n')
    metadata['rehearsal'] = 'pass-local-only'
    write_json(packet / 'packet.json', metadata)
    seal(packet)
    print(json.dumps({'packet': str(packet), 'head': head, 'rehearsal': metadata['rehearsal'],
                      'qualification': 'blocked', 'blockers': BLOCKERS}))


def verify(packet):
    packet = outside(Path(packet))
    metadata = json.loads((packet / 'packet.json').read_text())
    if metadata['head'] != clean_head():
        raise ValueError('packet does not match committed HEAD')
    for line in (packet / 'SHA256SUMS').read_text().splitlines():
        expected, name = line.split('  ', 1)
        path = (packet / name).resolve()
        if packet not in path.parents or digest(path) != expected:
            raise ValueError('checksum mismatch: ' + name)
    if digest(Path(metadata['core'])) != metadata['core_sha256']:
        raise ValueError('toolchain changed')
    if metadata['rehearsal'] != 'pass-local-only' or metadata['blockers'] != BLOCKERS:
        raise ValueError('incomplete or misleading packet')
    return metadata


def release_check(args):
    packet = outside(Path(args.packet))
    metadata = verify(packet)
    # Each execution retains a fresh log, including unsuccessful executions.
    attempt = Path(tempfile.mkdtemp(prefix='release-check-', dir=packet.parent))
    env = environment(attempt / 'caches', packet / 'proxy')
    env['CGO_ENABLED'] = '1'  # original race-detector requirement
    log = attempt / 'release-check.log'
    try:
        run(['make', 'release-check', 'GOCMD=' + metadata['core'],
             'GOTEST=' + metadata['core'] + ' test -p 2',
             'GOBUILD=' + metadata['core'] + ' build',
             'SUITE_OUT=' + str(attempt / 'ublk-suite')], ROOT, env, log)
    finally:
        write_json(attempt / 'candidate.json', {'head': metadata['head'], 'packet': str(packet),
                   'log_sha256': digest(log) if log.exists() else None})
    print(json.dumps({'release_check': 'pass', 'head': metadata['head'], 'evidence': str(attempt)}))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    staging = commands.add_parser('stage')
    for name in ['core', 'deps', 'out']:
        staging.add_argument('--' + name, required=True)
    for name in ['verify', 'release-check', 'qualify']:
        commands.add_parser(name).add_argument('--packet', required=True)
    args = parser.parse_args()
    if args.command == 'stage':
        stage(args)
    elif args.command == 'release-check':
        release_check(args)
    else:
        metadata = verify(args.packet)
        print(json.dumps(metadata, indent=2))
        if args.command == 'qualify':
            raise ValueError('qualification blocked: ' + '; '.join(BLOCKERS.values()))


if __name__ == '__main__':
    try:
        main()
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        raise SystemExit(str(error))
