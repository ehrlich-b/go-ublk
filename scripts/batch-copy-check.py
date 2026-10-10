#!/usr/bin/env python3
"""Check raw G4/G7 evidence; missing, mixed or malformed bundles never pass."""
import argparse
import importlib.util
import json
import math
from pathlib import Path
import re
import statistics
import sys

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location('batch_copy_guest', ROOT / 'scripts/batch-copy-guest.py')
guest = importlib.util.module_from_spec(spec)
spec.loader.exec_module(guest)


def close(a, b):
    if isinstance(a, (int, float)) and isinstance(b, (int, float)):
        return math.isfinite(a) and math.isfinite(b) and math.isclose(a, b, rel_tol=1e-9, abs_tol=1e-6)
    return a == b


def raw_file(directory, row, name):
    reference = row['raw'][name]
    path = guest.under(directory / reference['path'], directory)
    if not path.is_file() or guest.planner.digest(path) != reference['sha256']:
        raise ValueError(f'raw evidence hash changed/missing: {name}')
    return path


def read_raw(directory, row, name):
    return json.loads(raw_file(directory, row, name).read_text())


def expected_unsupported(entry, cohort, manifest):
    v = cohort['variants'][entry['variant']]
    bits = guest.json.loads(guest.planner.MANIFEST.read_text())['feature_bits']
    required = sum(bits[k] for k in v['requires'])
    reason = v.get('reason') if v['support'] == 'unsupported' else None
    if manifest['probe']['features'] & required != required:
        reason = 'required kernel capability absent in GET_FEATURES'
    if v['copy'] == 'zero' and manifest['marker']['panic_on_warn'] != '0':
        reason = 'pre-existing zero-copy UBSAN diagnostic with panic_on_warn enabled; no kernel setting changes'
    if v['backend'] == 'brd' and (not manifest['marker'].get('brd') or entry['phase'] == 'profile'):
        reason = 'brd is not pre-staged' if not manifest['marker'].get('brd') else 'brd has no server syscall profile'
    if entry['phase'] == 'profile' and not manifest['tools']['strace']:
        reason = 'strace unavailable for diagnostic profile'
    return reason, required


def command_output(command):
    outputs = [a.split('=', 1)[1] for a in command if a.startswith('--output=')]
    if len(outputs) != 1:
        raise ValueError('missing/extraneous fio output argument')
    return outputs[0]


def validate_complete(plan, cohort, entry, row, directory, manifest):
    v, g = row['variant_spec'], dict(row['geometry'])
    g['number_ios_per_job'] = entry['number_ios_per_job']
    if row['latency_type'] != 'fio_completion_clat' or row['metrics'].get('latency_type') != 'fio_completion_clat' or 'round_trip_ns' in row['metrics']:
        raise ValueError('completion latency confused with full round-trip latency')
    if not row['cleanup'].get('verified') or row['cleanup'] != read_raw(directory, row, 'cleanup.json'):
        raise ValueError('cleanup not proven by hashed receipt')
    if row['device_receipt'] != read_raw(directory, row, 'device.json'):
        raise ValueError('device receipt changed')
    effective = row['effective_geometry']
    if effective != row['device_receipt']['effective_geometry'] or effective['size_bytes'] != g['size_bytes']:
        raise ValueError('actual geometry differs from receipt')
    device = row['device_receipt']['device']
    binary_name = 'ublk-' + v['backend']
    if v['backend'] == 'brd':
        if not re.fullmatch('/dev/ram[0-9]+', device) or not row['device_receipt'].get('brd') or row['device_receipt']['brd'] != manifest['marker']['brd']:
            raise ValueError('brd ownership marker missing/changed')
        if effective['queues'] is not None or effective['depth'] is not None or row['binary_sha256'] is not None:
            raise ValueError('brd fixed geometry must be explicit context')
    else:
        if not re.fullmatch('/dev/ublkb[0-9]+', device):
            raise ValueError('unowned device path')
        if effective != {k: g[k] for k in ('queues', 'depth', 'size_bytes', 'max_io_bytes')}:
            raise ValueError('accepted queue/depth/buffer geometry mismatch')
        expected_binary = plan['provenance']['binaries'][binary_name]['sha256']
        if not expected_binary or row['binary_sha256'] != expected_binary:
            raise ValueError('mixed or missing binary hash')
        info = row['device_receipt']['info']
        bits = plan['manifest']['feature_bits']
        required = sum(bits[k] for k in v['requires'])
        if info['Features'] & required != required:
            raise ValueError('missing negotiated kernel capability')
        for name, wanted in (('AUTO_BUF_REG', v['copy'] == 'zero' and bool(manifest['probe']['features'] & bits['AUTO_BUF_REG'])), ('USER_COPY', v['copy'] == 'user'), ('SUPPORT_ZERO_COPY', v['copy'] == 'zero'), ('BATCH_IO', v['protocol'] == 'batch')):
            if bool(info['Features'] & bits[name]) != wanted:
                raise ValueError('silent negotiated mode fallback')
        if info['NumQueues'] != g['queues'] or info['QueueDepth'] != g['depth'] or info['MaxIOSize'] != g['max_io_bytes'] or info['State'] != 'live' or info['ID'] != int(device.removeprefix('/dev/ublkb')):
            raise ValueError('kernel readback differs from geometry/device')
        if row['cleanup'].get('registrations_remaining') != [] or row['cleanup'].get('stuck') != 0 or row['cleanup'].get('status') != 0:
            raise ValueError('registered or stuck device after cleanup')
    expected_oracle_hash = plan['provenance']['binaries']['verify']['sha256']
    if not expected_oracle_hash or row['oracle_binary_sha256'] != expected_oracle_hash:
        raise ValueError('byte-exact oracle binary hash differs')
    for stage in ('before', 'after'):
        oracle = guest.oracle_receipt(raw_file(directory, row, f'{stage}.oracle.log').read_text(), plan['manifest'])
        if row[f'oracle_{stage}'] != oracle:
            raise ValueError('byte-exact oracle receipt differs')
        expected_binary = str(Path(manifest['guest_root']) / plan['provenance']['binaries']['verify']['path'])
        if row['commands'][f'oracle_{stage}'] != guest.oracle_command(expected_binary, device, plan['manifest']):
            raise ValueError('byte-exact oracle command differs')
    for name, stage, receipt_name in (('precondition', 'precondition', 'precondition'), ('postcondition', 'precondition', 'postcondition')):
        raw = read_raw(directory, row, f'{name}.fio.json')
        expected = guest.correctness(raw, g['size_bytes'])
        if row[receipt_name] != expected:
            raise ValueError('missing/incomplete correctness or full-device preconditioning')
        command = row['commands'][name]
        if command != guest.fio_command(device, g, command_output(command), stage=stage):
            raise ValueError('changed correctness command')
    timed_command = row['commands']['timed']
    if timed_command != guest.fio_command(device, g, command_output(timed_command)):
        raise ValueError('changed measured workload/geometry/completion budget')
    warmup_command = row['commands']['warmup']
    if warmup_command != guest.fio_command(device, g, command_output(warmup_command), stage='warmup'):
        raise ValueError('changed warmup/preconditioning')
    metrics = guest.fio_metrics(read_raw(directory, row, 'timed.fio.json'), g)
    cpu = read_raw(directory, row, 'cpu.json')
    server_ns = 0
    if v['backend'] != 'brd':
        before, after = cpu['before'], cpu['after']
        if before['start_ticks'] != after['start_ticks'] or before['exe'] != after['exe'] or after['monotonic_ns'] <= before['monotonic_ns']:
            raise ValueError('invalid CPU interval or reused PID')
        expected_exe = str(Path(manifest['guest_root']) / plan['provenance']['binaries'][binary_name]['path'])
        if before['exe'] != expected_exe:
            raise ValueError('CPU interval is for another executable')
        if before['cpu_affinity'] != after['cpu_affinity'] or set(before['cpu_affinity']) - set(manifest['marker']['cpu_affinity']) or cpu['affinity'] != manifest['marker']['cpu_affinity']:
            raise ValueError('changed CPU budget')
        for snapshot in (before, after):
            if not snapshot.get('thread_affinities') or any(set(mask) - set(manifest['marker']['cpu_affinity']) for mask in snapshot['thread_affinities'].values()):
                raise ValueError('server thread CPU budget missing/escaped')
        for key in ('user_ticks', 'system_ticks'):
            if after[key] < before[key]:
                raise ValueError('CPU ticks decreased')
        if type(cpu['clock_ticks']) is not int or cpu['clock_ticks'] <= 0:
            raise ValueError('invalid CPU tick scale')
        server_ns = sum(after[key] - before[key] for key in ('user_ticks', 'system_ticks')) * 1e9 / cpu['clock_ticks']
    elif cpu['before'] is not None or cpu['after'] is not None:
        raise ValueError('brd server CPU cannot be attributed')
    if cpu.get('cgroup_before'):
        marker = manifest['marker']
        if marker.get('cpu_cgroup_exclusive') is not True or cpu['cgroup_before']['path'] != marker.get('cpu_cgroup'):
            raise ValueError('unproven kernel CPU accounting scope')
    metrics = guest.accounted_metrics(metrics, cpu, v)
    if set(row['metrics']) != set(metrics) or not all(close(row['metrics'][key], value) for key, value in metrics.items()):
        raise ValueError('normalized counts/bytes/CPU/RSS/tails differ from raw evidence')
    if entry['phase'] == 'profile':
        profile = guest.parse_perf(raw_file(directory, row, 'syscalls.txt').read_text())
        profile.update(syscalls_per_io=profile['syscalls'] / metrics['ios'], io_uring_enter_per_io=profile['io_uring_enter'] / metrics['ios'])
        if row['profile'] != profile:
            raise ValueError('syscall profile differs from raw evidence')
    elif row['profile'] is not None:
        raise ValueError('profiling counters mixed into timed measurement')
    return metrics


def gap(a, b):
    if min(a, b) <= 0 or not math.isfinite(a + b):
        raise ValueError('invalid A/A metric')
    return 200 * abs(a - b) / (a + b)


def compare(cohort, rows, rounds):
    primary = [r for r in rows if r['phase'] == 'timed' and r['kind'] == 'primary']
    if any(r['status'] == 'unsupported' for r in primary):
        return {'outcome': 'unsupported', 'reason': 'primary copy/protocol/baseline mode explicitly unsupported',
                'optimization_retention': 'REQUIRED-UNRUN'}
    metric = 'iops' if cohort['group'] == 'G4' else 'bandwidth_bytes_s'
    pilots = [r['metrics'][metric] for r in rows if r['kind'] == 'pilot']
    if len(pilots) != 2:
        raise ValueError('actual A/A pilot pair missing')
    round_gaps = []
    for number in range(1, rounds + 1):
        a = [r for r in primary if r['round'] == number and r['variant'] == 'A']
        aa = [r for r in rows if r['round'] == number and r['kind'] == 'aa' and r['status'] == 'complete']
        if len(a) != 1 or len(aa) != 1:
            raise ValueError('actual interleaved A/A repeats missing')
        round_gaps.append(gap(a[0]['metrics'][metric], aa[0]['metrics'][metric]))
    floor = max(gap(*pilots), math.sqrt(statistics.mean(v*v for v in round_gaps)))
    means = {v: statistics.mean(r['metrics'][metric] for r in primary if r['variant'] == v) for v in ('A', 'B')}
    difference = gap(means['A'], means['B'])
    context = cohort['variants']['B']['backend'] == 'brd'
    diagnostic_complete = all(r['status'] == 'complete' for r in rows if r['phase'] == 'profile')
    metric_names = ('iops', 'bandwidth_bytes_s', 'cpu_ns_io', 'clat_p50_ns', 'clat_p99_ns', 'clat_p999_ns',
                    'rss_before_bytes', 'rss_after_bytes', 'server_peak_rss_bytes', 'read_percent_actual',
                    'kernel_read_completions', 'kernel_write_completions')
    summary = {}
    for variant in ('A', 'B'):
        selected = [r for r in primary if r['variant'] == variant]
        summary[variant] = {name: statistics.mean(r['metrics'][name] for r in selected)
                            if all(r['metrics'].get(name) is not None for r in selected) else None
                            for name in metric_names}
        for name in ('ios', 'io_bytes', 'logical_transport_copy_bytes', 'backend_transfer_bytes'):
            summary[variant][name] = sum(r['metrics'][name] for r in selected) if all(r['metrics'].get(name) is not None for r in selected) else None
    outcome, reason = 'inconclusive', 'throughput signal is within twice the measured A/A floor'
    regressions = []
    fully_attributed = all(r['metrics'].get('kernel_cpu_ns') is not None for r in primary)
    if context:
        reason = 'brd fixed geometry is context'
    elif not fully_attributed:
        reason = 'kernel CPU attribution REQUIRED-UNRUN; reported CPU-ns/I/O covers fio and server only'
    elif not diagnostic_complete:
        reason = 'separate syscall/submission diagnostic incomplete'
    elif difference > 2*floor:
        # Additional CPU and tail floors are measured from the same A/A repeats.
        for name in ('cpu_ns_io', 'clat_p99_ns', 'clat_p999_ns'):
            pilot_values = [r['metrics'][name] for r in rows if r['kind'] == 'pilot']
            aa_gaps = []
            for number in range(1, rounds + 1):
                a = next(r for r in primary if r['round'] == number and r['variant'] == 'A')
                aa = next(r for r in rows if r['round'] == number and r['kind'] == 'aa')
                aa_gaps.append(gap(a['metrics'][name], aa['metrics'][name]))
            noise = max(gap(*pilot_values), math.sqrt(statistics.mean(v*v for v in aa_gaps)))
            a, b = summary['A'][name], summary['B'][name]
            if b > a and gap(a, b) > 2*noise:
                regressions.append({'metric': name, 'aa_floor_percent': noise, 'ab_gap_percent': gap(a,b)})
        outcome = 'pass' if means['B'] > means['A'] and not regressions else 'fail'
        reason = 'matched B throughput improves beyond noise with no measured CPU/tail regression' if outcome == 'pass' else 'B loses throughput or regresses CPU/tails beyond measured noise'
    return {'outcome': outcome, 'metric': metric, 'mean_A': means['A'], 'mean_B': means['B'],
            'aa_floor_percent': floor, 'ab_gap_percent': difference,
            'throughput_signal_beyond_noise': difference > 2*floor,
            'faster_variant': max(means, key=means.get) if difference > 2*floor and not context else None,
            'reason': reason, 'regressions': regressions, 'summary': summary,
            'profiles': {r['variant']: r.get('profile') for r in rows if r['phase'] == 'profile'},
            'diagnostic_profile_complete': diagnostic_complete,
            'latency': 'fio completion clat p50/p99/p99.9; not full round-trip',
            'copy_bytes': 'actual fio bytes plus labelled logical path estimates; actual memcpy bytes unmeasured',
            'optimization_retention': 'REQUIRED-UNRUN: independent final six-kernel correctness and final-head integration'}


def validate_bundle(plan, cohort, directory, *, allow_fixture=False):
    directory = Path(directory)
    manifest = json.loads((directory / 'manifest.json').read_text())
    if manifest.get('fixture') and not allow_fixture:
        raise ValueError('synthetic fixture cannot be admitted as performance evidence')
    if manifest.get('schema') != 1 or manifest.get('status') != 'complete' or manifest.get('cohort') != cohort['id']:
        raise ValueError('incomplete/mixed bundle manifest')
    if manifest['provenance'] != plan['provenance'] or manifest['provenance']['dirty']:
        raise ValueError('mixed source hashes or dirty source')
    if manifest['plan_sha256'] != guest.planner.digest(plan['_path']):
        raise ValueError('plan hash changed')
    dependency = plan['dependency']['final_wave3_dispatch_head']
    if not re.fullmatch('[0-9a-f]{40}', dependency):
        raise ValueError('final dispatch dependency missing')
    if not Path(manifest['guest_root']).is_absolute():
        raise ValueError('guest source root missing')
    guest.marker_check(manifest['marker'], plan, hostname=manifest['marker']['hostname'],
                       kernel=manifest['kernel_release'], guest_kind=manifest['guest_kind'])
    if not manifest['kernel_release'].startswith(cohort['kernel_series'] + '.'):
        raise ValueError('kernel series differs')
    probe = manifest['probe']
    if probe.get('known') is not True or probe.get('devices'):
        raise ValueError('missing kernel capability or clean-registration probe')
    p = plan['provenance']
    tree_digest = guest.planner.hashlib.sha256(json.dumps(p['sources'], sort_keys=True).encode()).hexdigest()
    if tree_digest != p['tree_sha256']:
        raise ValueError('source inventory digest changed')
    build = manifest['build_receipt']
    if build['head'] != p['head'] or build['tree_sha256'] != p['tree_sha256'] or build['binaries'] != {k: v['sha256'] for k, v in p['binaries'].items()}:
        raise ValueError('binary/source build binding changed')
    for name, data in p['binaries'].items():
        help_text = manifest['cli_help'][name]
        required_flags = plan['manifest']['cli_help']['required_flags'] if name != 'verify' else ('-device','-duration','-size','-seed','-direct')
        if any(not re.search(r'^\s+' + re.escape(flag) + r'(?:\s|$)', help_text, re.M) for flag in required_flags):
            raise ValueError('actual binary CLI help missing requested selector')
    if not manifest.get('fio_version') or not manifest['marker'].get('cpu_affinity') or manifest['marker'].get('gomaxprocs') != 2 or manifest['marker'].get('panic_on_warn') not in ('0', '1'):
        raise ValueError('missing toolchain/CPU/kernel policy provenance')
    rows = json.loads((directory / 'rows.json').read_text())
    if len(rows) != len(cohort['schedule']):
        raise ValueError('incomplete planned rows including unsupported modes/profiles')
    for sequence, (row, entry) in enumerate(zip(rows, cohort['schedule'])):
        if any(row[key] != value for key, value in entry.items()) or row['sequence'] != sequence:
            raise ValueError('schedule not interleaved as planned or row duplicated')
        if row['source_head'] != p['head'] or row['tree_sha256'] != p['tree_sha256'] or row['kernel_release'] != manifest['kernel_release']:
            raise ValueError('mixed row provenance')
        if row['geometry'] != cohort['geometry'] or row['variant_spec'] != cohort['variants'][entry['variant']]:
            raise ValueError('queue geometry, data semantics or mode changed')
        reason, required = expected_unsupported(entry, cohort, manifest)
        if reason:
            if row['status'] != 'unsupported' or row['reason'] != reason or row['capability_required'] != required or row['capability_actual'] != probe['features']:
                raise ValueError('unsupported mode silently run/fallback or missing explicit row')
        else:
            if row['status'] != 'complete':
                raise ValueError('supported trial missing/incomplete')
            validate_complete(plan, cohort, entry, row, directory, manifest)
    report = compare(cohort, rows, plan['rounds'])
    report.update(cohort=cohort['id'], evidence='pass', rows=len(rows),
                  actual_completed_ios=sum(r['metrics']['ios'] for r in rows if r['status'] == 'complete'),
                  actual_io_bytes=sum(r['metrics']['io_bytes'] for r in rows if r['status'] == 'complete'),
                  timed_rows=sum(r['status'] == 'complete' and r['phase'] == 'timed' for r in rows),
                  profile_rows=sum(r['status'] == 'complete' and r['phase'] == 'profile' for r in rows),
                  unsupported_rows=sum(r['status'] == 'unsupported' for r in rows))
    return report


def check(plan, results, cohort_id=None):
    cohorts = {c['id']: c for c in plan['cohorts'] if not cohort_id or c['id'] == cohort_id}
    if not cohorts:
        raise ValueError('unknown requested cohort')
    results = Path(results)
    bundles = [results] if (results / 'manifest.json').is_file() else [p.parent for p in results.glob('*/manifest.json')]
    if not bundles:
        raise ValueError('absent results: no supplied guest result bundles')
    found, reports, errors = set(), [], []
    for directory in bundles:
        try:
            identity = json.loads((directory / 'manifest.json').read_text())['cohort']
            if identity not in cohorts or identity in found:
                raise ValueError('mixed/unknown/duplicate cohort bundle')
            found.add(identity)
            reports.append(validate_bundle(plan, cohorts[identity], directory))
        except (ValueError, OSError, KeyError, TypeError, ZeroDivisionError) as exc:
            errors.append(f'{directory.name}: {exc}')
    missing = sorted(set(cohorts) - found)
    if missing:
        errors.append(f'{len(missing)} planned cohorts absent; first: {missing[0]}')
    if errors:
        return {'outcome': 'fail', 'errors': errors, 'cohorts': reports}, 2
    outcomes = {r['outcome'] for r in reports}
    outcome = 'fail' if 'fail' in outcomes else 'unsupported' if outcomes == {'unsupported'} else 'inconclusive' if 'inconclusive' in outcomes or 'unsupported' in outcomes else 'pass'
    return {'outcome': outcome, 'cohorts': reports, 'optimization_retention': 'REQUIRED-UNRUN'}, {'pass': 0, 'fail': 2, 'inconclusive': 3, 'unsupported': 4}[outcome]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--plan', required=True)
    parser.add_argument('--results', required=True)
    parser.add_argument('--cohort', help='Explicitly check only this bounded cohort; full plan is default')
    parser.add_argument('--out')
    args = parser.parse_args()
    try:
        plan = guest.read_plan(args.plan)
        plan['_path'] = args.plan
        report, code = check(plan, args.results, args.cohort)
    except (ValueError, OSError, KeyError, TypeError) as exc:
        report, code = {'outcome': 'fail', 'errors': [str(exc)]}, 2
    if args.out:
        guest.save(guest.under(args.out, ROOT / '.scratch'), report)
    print(json.dumps(report, indent=2, sort_keys=True))
    return code


if __name__ == '__main__':
    sys.exit(main())
