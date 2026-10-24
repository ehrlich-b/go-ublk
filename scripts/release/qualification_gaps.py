#!/usr/bin/env python3
"""Offline qualification ledger; integrity and format checks never authorize a release."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import tarfile

ROOT = Path(__file__).resolve().parents[2]
OBLIGATIONS = {
    'A1': 'Original release-check, all supported kernels, retained skips and exceptions, systemd crash/upgrade with verified I/O.',
    'A2': 'Immutable final-SHA source/artifacts, toolchain/dependencies, migration/changelog/support/rollback and accepted lifecycle/benchmark packets.',
    'A3': 'Clean-cache external consumer through qualified owned compatibility proxy/artifacts without public or VCS fallback.',
    'A4': 'One final-SHA release packet and adapter after the Claude reset; publication remains a separate action.',
    'pm-go-ublk-source-contract': 'Accepted final-SHA source/API contract.',
    'pm-go-ublk-kernel-acceptance': 'Accepted full documented kernel/distro scope; six dispatch kernels are insufficient.',
    'pm-go-ublk-file-durability': 'Accepted final-SHA file durability, fsync, caps and persistence evidence.',
    'pm-go-ublk-raw-floor': 'Accepted final-SHA raw-floor benchmark with matching kernel/image/corpus identities.',
    'pm-go-ublk-onboarding': 'Accepted final-SHA external consumer/onboarding evidence.',
    'dl-core': 'Owned toolchain endpoint trust, TLS/auth/access/routing/retention and no public fallback.',
    'dl-deps': 'Owned dependency endpoint trust, TLS/auth/access/routing/retention and no public fallback.',
    'lifecycle': 'Accepted systemd crash/upgrade handoff, mounted filesystem, verifying writer, zero I/O errors.',
    'benchmark': 'Accepted measured benchmark; synthetic/fabricated provenance is insufficient.',
    'reset': 'Recorded Claude reset preceding final delivery.',
}
POLICY = ['site/content/go-ublk/releases.md', 'test/matrix/distros.tsv',
          'test/matrix/results/kernels.json', 'test/matrix/results/matrix.json',
          'test/matrix/results/runs-detail.json', 'site/content/guide/kernel-bugs.md',
          'docs/release/CANDIDATE.md']
IDENTITIES = ('final_sha', 'source_sha256', 'binary_sha256', 'toolchain_sha256', 'dependency_sha256')


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def load(path):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError('duplicate JSON key: ' + key)
            result[key] = value
        return result
    return json.loads(Path(path).read_text(), object_pairs_hook=unique)


def inside(root, name):
    if not isinstance(name, str) or not name or Path(name).is_absolute():
        raise ValueError('relative evidence path required')
    path = (root / name).resolve(strict=True)
    if root.resolve() not in path.parents or not path.is_file():
        raise ValueError('evidence escapes packet or is not a file')
    return path


def reference(root, ref):
    if not isinstance(ref, dict) or not re.fullmatch('[0-9a-f]{64}', ref.get('sha256', '')):
        raise ValueError('missing evidence digest')
    path = inside(root, ref.get('path'))
    if digest(path) != ref['sha256']:
        raise ValueError('evidence digest mismatch: ' + str(ref['path']))
    return path


def required_matrix():
    """Use the shipped full policy, never a packet-supplied abbreviated scope."""
    rows = {r['id'] for r in load(ROOT / 'test/matrix/results/kernels.json')}
    rows.update(r['id'] for r in load(ROOT / 'test/matrix/results/matrix.json')['runs'])
    rows.update(line.split('\t')[0] for line in (ROOT / 'test/matrix/distros.tsv').read_text().splitlines()
                if line and not line.startswith('#'))
    return sorted(rows)


def safe_environment(env):
    if not isinstance(env, dict):
        return False
    proxy = env.get('GOPROXY', '')
    return (isinstance(proxy, str) and proxy.startswith('file:///')
            and not any(x in proxy for x in [',', '|', '\n', '\r', '?', '#'])
            and env.get('GOVCS') == '*:off' and env.get('GOTOOLCHAIN') == 'local'
            and env.get('GONOPROXY') == 'none' and env.get('GOPRIVATE') == ''
            and env.get('GOSUMDB') == 'off' and env.get('GONOSUMDB') == 'none'
            and env.get('GOENV') == 'off' and env.get('GOWORK') == 'off')


def inspect_packet(packet, expected_head):
    """Check an immutable packet without depending on its original absolute paths."""
    metadata = load(packet / 'packet.json')
    if not isinstance(metadata, dict):
        raise ValueError('packet metadata must be an object')
    if not re.fullmatch('[0-9a-f]{40}', expected_head) or metadata['head'] != expected_head:
        raise ValueError('stale packet or changed final SHA')
    sums = {}
    for line in (packet / 'SHA256SUMS').read_text().splitlines():
        sha, name = line.split('  ', 1)
        if name in sums or digest(inside(packet, name)) != sha:
            raise ValueError('checksum mismatch or duplicate: ' + name)
        sums[name] = sha
    required = ['packet.json', 'source.tar.gz', 'linux-amd64.tar.gz', 'dependency-inputs.json',
                'historical-support.json', 'SUPPORT.md', 'PACKET.md', 'logs/artifacts.log',
                'logs/consumer.log', 'consumer-environment.json', 'consumer/go.mod']
    required += ['context/' + name for name in POLICY]
    for name in required:
        if name not in sums:
            raise ValueError('missing checksum row: ' + name)
    for name in POLICY:
        if digest(packet / 'context' / name) != digest(ROOT / name):
            raise ValueError('policy/history changed: ' + name)
    history = load(packet / 'historical-support.json')
    if (history['candidate'] != expected_head
            or history['runs'] != load(ROOT / 'test/matrix/results/matrix.json')['runs']
            or history['runs_detail'] != load(ROOT / 'test/matrix/results/runs-detail.json')):
        raise ValueError('historical skips/exceptions changed')
    prefix = 'go-ublk-' + expected_head + '/'
    with tarfile.open(packet / 'source.tar.gz') as archive:
        names = [m.name for m in archive if m.isfile()]
        if not names or any(not n.startswith(prefix) or '..' in Path(n).parts for n in names):
            raise ValueError('source archive final SHA mismatch')
    dependencies = load(packet / 'dependency-inputs.json')
    if len(dependencies) != 3:
        raise ValueError('missing dependency provenance')
    for row in dependencies:
        name = Path(row['input']).name
        if name not in ['v0.28.0.mod', 'v0.28.0.info', 'v0.28.0.zip']:
            raise ValueError('unexpected dependency')
        if digest(packet / 'proxy/golang.org/x/sys/@v' / name) != row['sha256']:
            raise ValueError('dependency mismatch')
        if 'proxy/golang.org/x/sys/@v/' + name not in sums:
            raise ValueError('missing dependency checksum row')
    if not safe_environment(load(packet / 'consumer-environment.json')):
        raise ValueError('public/VCS fallback or inherited bypass')
    return metadata, dict(final_sha=expected_head, source_sha256=sums['source.tar.gz'],
                          binary_sha256=sums['linux-amd64.tar.gz'],
                          toolchain_sha256=metadata['core_sha256'],
                          dependency_sha256=digest(packet / 'dependency-inputs.json'))


def check_record(packet, record, identities):
    if not isinstance(record, dict):
        raise ValueError('missing accepted evidence record')
    if record.get('identities') != identities:
        raise ValueError('final SHA/source/binary/dependency/toolchain identity mismatch')
    if record.get('provenance') != 'measured' or record.get('synthetic') is not False:
        raise ValueError('synthetic or fabricated provenance')
    if record.get('status') != 'accepted':
        raise ValueError('unaccepted evidence')
    evidence = reference(packet, record.get('evidence'))
    acceptance = load(reference(packet, record.get('acceptance')))
    if not isinstance(acceptance, dict):
        raise ValueError('acceptance must be an object')
    # This validates linkage only. There is no trust root for authenticating acceptance.
    if (acceptance.get('evidence_sha256') != digest(evidence)
            or acceptance.get('identities') != identities or not acceptance.get('accepted_by')):
        raise ValueError('acceptance not bound to evidence and identities')
    for key in ['kernel', 'image', 'corpus']:
        reference(packet, record.get(key))
    payload = load(evidence)
    if not isinstance(payload, dict):
        raise ValueError('evidence must be an object')
    for key in ['kernel', 'image', 'corpus']:
        if payload.get(key + '_sha256') != record[key]['sha256']:
            raise ValueError(key + ' identity mismatch')
    return payload


def evaluate(packet, expected_head):
    packet = Path(packet).resolve()
    rows = {key: {'id': key, 'requirement': value, 'status': 'HOLD', 'gaps': []}
            for key, value in OBLIGATIONS.items()}
    errors = []
    identities = None
    try:
        metadata, identities = inspect_packet(packet, expected_head)
    except (OSError, ValueError, KeyError, TypeError, tarfile.TarError) as error:
        errors.append('packet integrity: ' + str(error))
        metadata = {}
    try:
        claims = load(packet / 'qualification-evidence.json')
        if not isinstance(claims, dict):
            raise ValueError('qualification evidence must be an object')
        if claims.get('final_sha') != expected_head:
            raise ValueError('changed final SHA in qualification evidence')
        records = claims['obligations']
        if not isinstance(records, dict) or set(records) != set(OBLIGATIONS):
            raise ValueError('missing/unknown obligation row')
    except (OSError, ValueError, KeyError, TypeError) as error:
        errors.append('qualification evidence: ' + str(error))
        records = {}
    matrix = required_matrix()
    for key, row in rows.items():
        try:
            if identities is None:
                raise ValueError('packet integrity unavailable')
            record = records.get(key)
            payload = check_record(packet, record, identities)
            if key in ['A1', 'pm-go-ublk-kernel-acceptance']:
                runs = record.get('matrix', [])
                if (not isinstance(runs, list) or not all(isinstance(r, dict) for r in runs)
                        or len(runs) != len(matrix) or {r['id'] for r in runs} != set(matrix)):
                    raise ValueError('missing distro/kernel rows; full documented matrix required')
                for run in runs:
                    result = check_record(packet, run, identities)
                    if result.get('id') != run['id'] or result.get('all_tests_pass') is not True:
                        raise ValueError('unaccepted kernel result or unexplained exception')
                if payload.get('release_check_exit') != 0 or payload.get('skips_retained') is not True:
                    raise ValueError('original release-check/skips missing')
            if key in ['A2', 'lifecycle']:
                if not all(payload.get(k) is True for k in ['systemd', 'mounted_filesystem', 'verifying_writer', 'crash', 'upgrade']):
                    raise ValueError('unaccepted lifecycle packet')
                if payload.get('io_errors') != 0:
                    raise ValueError('lifecycle I/O errors or missing count')
            if key in ['benchmark', 'pm-go-ublk-raw-floor']:
                if payload.get('measured') is not True or not payload.get('raw_samples'):
                    raise ValueError('fabricated benchmark or missing raw samples')
            if key in ['A3', 'dl-core', 'dl-deps']:
                if payload.get('route') != 'owned' or payload.get('public_fallback') is not False:
                    raise ValueError('local rehearsal/public fallback cannot qualify owned endpoints')
                if not all(payload.get(k) is True for k in ['tls', 'authentication', 'routing', 'retention', 'separate_host', 'trust']):
                    raise ValueError('owned endpoint qualification incomplete')
            if key in ['A4', 'reset'] and payload.get('reset_before_delivery') is not True:
                raise ValueError('missing reset sequence evidence')
            row['evidence_format_valid'] = True
        except (OSError, ValueError, KeyError, TypeError) as error:
            row['evidence_format_valid'] = False
            row['gaps'].append(str(error))
        if errors:
            row['gaps'].extend(errors)
        row['gaps'].append('Original qualify remains blocked; offline acceptance records have no authenticated trust root.')
    return {'schema': 1, 'status': 'HOLD', 'release_qualified': False,
            'final_sha': expected_head, 'packet_head': metadata.get('head'),
            'offline': True, 'local_rehearsal': metadata.get('rehearsal'),
            'required_matrix': matrix, 'errors': errors,
            'format_valid': not errors and all(r['evidence_format_valid'] for r in rows.values()),
            'obligations': list(rows.values()), 'original_blockers': metadata.get('blockers', {})}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--packet', required=True, type=Path)
    parser.add_argument('--out', required=True, type=Path)
    parser.add_argument('--offline', required=True, action='store_true')
    parser.add_argument('--expected-head', required=True, help='Independently pinned full final source SHA')
    args = parser.parse_args()
    out = args.out.resolve()
    if out == ROOT or ROOT in out.parents or args.packet.resolve() in out.parents:
        parser.error('output must be outside source and immutable packet')
    report = evaluate(args.packet, args.expected_head)
    out.parent.mkdir(parents=True, exist_ok=True)
    with out.open('x') as stream:
        json.dump(report, stream, indent=2, sort_keys=True)
        stream.write('\n')
    print(json.dumps({'status': report['status'], 'out': str(out), 'format_valid': report['format_valid']}))
    return 1


if __name__ == '__main__':
    raise SystemExit(main())
