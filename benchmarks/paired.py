#!/usr/bin/env python3
"""Offline paired fio manifest compiler and evidence checker. Never executes workloads."""
import argparse
import hashlib
import itertools
import json
import math
import re
import sys
from datetime import datetime
from decimal import Decimal, InvalidOperation
from pathlib import Path

MAX_INPUT = 16 * 1024 * 1024
MAX_RUNS = 1120
SHA = re.compile(r'^[0-9a-f]{64}$')
COMMIT = re.compile(r'^[0-9a-f]{40}$')
SERVERS = ('go-ublk', 'ublksrv')
PROFILES = (('randread', 4096), ('randread', 16384), ('randread', 131072),
            ('randwrite', 4096), ('randwrite', 16384), ('randwrite', 131072),
            ('read', 4096), ('read', 16384), ('read', 131072),
            ('write', 4096), ('write', 16384), ('write', 131072),
            ('randrw', 4096), ('randrw', 16384))

class Invalid(ValueError):
    pass

def require(ok, message):
    if not ok:
        raise Invalid(message)

def digest(data):
    return hashlib.sha256(data).hexdigest()

# Bound every JSON number before it can be copied into a report or used in
# arithmetic. The interval leaves headroom for unit conversions, aggregation,
# and ratios. Parsing tokens first also catches overflow and underflow before
# Python converts them to infinity or zero.
MAX_NUMBER = Decimal('1e100')
MIN_NONZERO = Decimal('1e-100')

class NumericToken:
    def __init__(self, text, integer=False):
        self.text, self.integer = text, integer

class ObjectPairs:
    def __init__(self, pairs):
        self.pairs = pairs

def parse_json(data, label):
    try:
        value = json.loads(data, parse_int=lambda s: NumericToken(s, True),
                           parse_float=NumericToken, parse_constant=NumericToken,
                           object_pairs_hook=ObjectPairs)
        def validate(item, path):
            if isinstance(item, NumericToken):
                try:
                    n = Decimal(item.text)
                    valid = n.is_finite() and n.copy_abs() <= MAX_NUMBER and (n.is_zero() or n.copy_abs() >= MIN_NONZERO)
                except InvalidOperation:
                    valid = False
                require(valid, 'invalid numeric value at ' + path)
                return int(item.text) if item.integer else float(n)
            if isinstance(item, list):
                return [validate(v, path + '[' + str(i) + ']') for i, v in enumerate(item)]
            if isinstance(item, ObjectPairs):
                result = {}
                for k, v in item.pairs:
                    field = path + '[' + json.dumps(k, ensure_ascii=True) + ']'
                    require(k not in result, 'duplicate JSON member at ' + field)
                    result[k] = validate(v, field)
                return result
            return item
        return validate(value, '$')
    except Invalid as e:
        raise Invalid(label + ': ' + str(e)) from e
    except (ValueError, UnicodeDecodeError, RecursionError) as e:
        raise Invalid(label + ': ' + str(e)) from e

def read_json(path):
    with open(path, 'rb') as f:
        data = f.read(MAX_INPUT + 1)
    require(len(data) <= MAX_INPUT, 'input too large')
    return parse_json(data, 'invalid JSON'), data

def identity(value, name):
    require(isinstance(value, str) and value.strip() == value and bool(value) and value.lower() not in ('unknown', 'none', 'n/a'), 'missing ' + name)

def integer(value, name, low, high):
    require(type(value) is int and low <= value <= high, 'invalid ' + name)

def unique_subset(values, allowed, name, numeric=False):
    require(isinstance(values, list) and values and len(values) <= len(allowed), 'invalid ' + name)
    if numeric:
        require(all(type(v) is int for v in values), 'invalid ' + name)
    require(all(v in allowed for v in values) and len(set(values)) == len(values), 'invalid ' + name)
    return [v for v in allowed if v in values]

# Version 1 describes only facts whose meanings are shared by both servers.
# Unknown feature keys and values are refused, rather than treated as equivalent.
FEATURES = ('discard', 'flush', 'fua', 'write_zeroes', 'zoned', 'volatile_write_cache')
CONTRACT_FIELDS = ('version', 'backend', 'copy_mode', 'queue_count', 'queue_depth',
                   'logical_block_bytes', 'physical_block_bytes', 'capacity_bytes', 'features')

def server_declarations(server, queues, name):
    require(isinstance(server, dict) and set(server) == {'device_identity', 'backing_identity', 'declarations'}, 'invalid ' + name + ' server')
    for key in ('device_identity', 'backing_identity'):
        identity(server.get(key), name + ' ' + key)
    declarations = server.get('declarations')
    require(isinstance(declarations, list) and len(declarations) == len(queues), 'missing ' + name + ' declarations')
    by_queue = {}
    for declaration in declarations:
        require(isinstance(declaration, dict) and set(declaration) == {'argv', 'contract'}, 'invalid ' + name + ' declaration')
        argv = declaration['argv']
        require(isinstance(argv, list) and argv and len(argv) <= 256, 'invalid ' + name + ' argv')
        for arg in argv:
            require(isinstance(arg, str) and '\x00' not in arg, 'invalid ' + name + ' argv')
        identity(argv[0], name + ' executable')
        contract = declaration['contract']
        require(isinstance(contract, dict) and set(contract) == set(CONTRACT_FIELDS), 'missing or unsupported ' + name + ' contract facts')
        require(type(contract['version']) is int and contract['version'] == 1, 'unsupported server contract version')
        require(contract['backend'] in ('file', 'null'), 'unsupported backend class')
        require(contract['copy_mode'] in ('copy', 'zero-copy'), 'unsupported copy mode')
        integer(contract['queue_count'], 'negotiated queue count', 1, 65535)
        integer(contract['queue_depth'], 'negotiated queue depth', 1, 65535)
        for key in ('logical_block_bytes', 'physical_block_bytes', 'capacity_bytes'):
            integer(contract[key], key, 1, 2**63-1)
        logical, physical, capacity = (contract[k] for k in ('logical_block_bytes', 'physical_block_bytes', 'capacity_bytes'))
        require(physical % logical == 0 and capacity % physical == 0, 'invalid server geometry')
        features = contract['features']
        require(isinstance(features, dict) and set(features) == set(FEATURES) and
                all(type(features[k]) is bool for k in FEATURES), 'missing or unsupported feature facts')
        q = contract['queue_count']
        require(q in queues and q not in by_queue, 'invalid or duplicate queue declaration')
        by_queue[q] = declaration
    return by_queue

def compile_manifest(c):
    require(isinstance(c, dict), 'config must be object')
    require(c.get('version') == 2 and type(c.get('version')) is int,
            'legacy or unsupported config: migrate to version 2 structured server declarations')
    require(isinstance(c.get('sources'), dict) and isinstance(c.get('servers'), dict), 'missing server sources or declarations')
    for s in SERVERS:
        require(isinstance(c['sources'].get(s), str) and bool(COMMIT.fullmatch(c['sources'][s])), 'missing source SHA')
    for key in ('kernel', 'kernel_config_sha256', 'environment', 'fio_version', 'placement'):
        identity(c.get(key), key)
    require(bool(SHA.fullmatch(c['kernel_config_sha256'])), 'invalid kernel config hash')
    queues = unique_subset(c.get('queues'), (1, 4), 'queues', numeric=True)
    depths = unique_subset(c.get('depths'), (1, 8, 32, 128), 'depths', numeric=True)
    declarations = {s: server_declarations(c['servers'].get(s), queues, s) for s in SERVERS}
    require(c['servers']['go-ublk']['backing_identity'] != c['servers']['ublksrv']['backing_identity'], 'backing identities must differ')
    profiles = c.get('profiles')
    require(isinstance(profiles, list) and len(profiles) <= len(PROFILES), 'invalid profiles')
    require(all(isinstance(p, list) and len(p) == 2 for p in profiles), 'invalid profile')
    require(all(type(p[0]) is str and type(p[1]) is int for p in profiles), 'invalid profile')
    profiles = unique_subset([tuple(p) for p in profiles], PROFILES, 'profiles')
    repeats = c.get('repeats')
    integer(repeats, 'repeats', 1, 5)
    # Bound before building any Cartesian product or run list.
    require(len(queues) * len(depths) * len(profiles) * repeats * 2 <= MAX_RUNS, 'matrix too large')
    for key, low, high in (('size_bytes', 131072, 2**63-1), ('seed', 0, 2**31-1), ('warmup_seconds', 1, 3600), ('measurement_seconds', 1, 86400)):
        integer(c.get(key), key, low, high)
    require(c['warmup_seconds'] == 10 and c['measurement_seconds'] == 60, 'plan requires 10s ramp and 60s runtime')
    require(c['size_bytes'] % (max(queues) * 131072) == 0, 'size must divide into aligned worker ranges')
    unsupported = c.get('unsupported', [])
    require(isinstance(unsupported, list) and len(unsupported) <= len(queues)*len(depths)*len(profiles), 'invalid unsupported cells')
    all_cells = {(q, d, p[0], p[1]) for q, d, p in itertools.product(queues, depths, profiles)}
    require(all(isinstance(x, list) and len(x) == 4 for x in unsupported), 'invalid unsupported cell')
    require(all(type(x[0]) is int and type(x[1]) is int and type(x[2]) is str and type(x[3]) is int
                for x in unsupported), 'invalid unsupported cell')
    unsupported_set = {tuple(x) for x in unsupported}
    require(len(unsupported_set) == len(unsupported) and unsupported_set <= all_cells, 'invalid unsupported cell')
    for q, d, rw, bs in all_cells - unsupported_set:
        a, b = (declarations[s][q]['contract'] for s in SERVERS)
        require(a == b, 'incompatible server contracts for queue count ' + str(q))
        require(d <= a['queue_depth'], 'cell exceeds negotiated queue depth; mark unsupported')
        require(bs % a['logical_block_bytes'] == 0 and c['size_bytes'] <= a['capacity_bytes'] and
                (c['size_bytes'] // q) % a['logical_block_bytes'] == 0,
                'cell incompatible with server geometry; mark unsupported')
    runs = []
    for q, d, p in itertools.product(queues, depths, profiles):
        cell = (q, d, p[0], p[1])
        if cell in unsupported_set:
            continue
        size = c['size_bytes'] // q
        for repeat in range(1, repeats + 1):
            for order, server in enumerate(SERVERS if repeat % 2 else SERVERS[::-1], 1):
                rid = f'q{q}-d{d}-{p[0]}-{p[1]}-r{repeat}-{server}'
                workers = [{'name': f'worker{i}', 'offset': i*size, 'size': size} for i in range(q)]
                runs.append({'id': rid, 'cell': list(cell), 'repeat': repeat, 'order': order,
                             'server': server, 'server_declaration': declarations[server][q], 'raw_identity': rid + '.json', 'workers': workers,
                             'command_description': {'executable': 'fio', 'device': '<DISPOSABLE_DEVICE:' + server + '>',
                              'rw': p[0], 'bs': p[1], 'iodepth': d, 'numjobs': q, 'ioengine': 'libaio',
                              'direct': 1, 'time_based': 1, 'ramp_time': 10, 'runtime': 60,
                              'randseed': c['seed'], 'rwmixread': 70 if p[0] == 'randrw' else None,
                              'output_format': 'json+', 'workers': workers}})
    require(len({r['id'] for r in runs}) == len(runs), 'duplicate run id')
    return {'version': 2, 'config': c, 'runs': runs, 'unsupported': [list(x) for x in sorted(unsupported_set)]}

def number(x, name):
    require(type(x) in (int, float) and math.isfinite(x) and x >= 0, 'invalid ' + name)
    return x

def stamp(x):
    identity(x, 'timestamp')
    try:
        t = datetime.fromisoformat(x.replace('Z', '+00:00'))
        require(t.utcoffset() is not None, 'timestamp needs timezone')
        return t.timestamp()
    except (ValueError, OverflowError) as e:
        raise Invalid('invalid timestamp') from e

def metric(direction, key):
    # fio reports bw_bytes in bytes/sec. Older fio bw is KiB/sec.
    if key == 'bw':
        if 'bw_bytes' in direction:
            return number(direction['bw_bytes'], 'bw_bytes')
        return number(direction.get('bw'), 'bw') * 1024
    return number(direction.get('iops'), 'iops')

def latency(direction, prefix):
    found = [u for u in ('ns', 'us', 'ms') if prefix + '_' + u in direction]
    require(len(found) == 1, 'missing or ambiguous ' + prefix + ' units')
    unit = found[0]
    values = direction[prefix + '_' + unit].get('percentile', {})
    result = {}
    for p in ('50.000000', '95.000000', '99.000000', '99.900000'):
        result[p] = number(values.get(p), prefix + ' percentile') * {'ns': 1, 'us': 1000, 'ms': 1000000}[unit]
    return result

# fio emits direction runtime in integer milliseconds. Allow one millisecond on
# either side for reporting/clock rounding, not a percentage of the workload.
FIO_ROUNDING_MS = 1
OPTION_LIMITS = {'bs': 2**63 - 1, 'iodepth': 2**31 - 1,
                 'offset': 2**63 - 1, 'size': 2**63 - 1,
                 'direct': 1, 'time_based': 1, 'ramp_time': 3600,
                 'runtime': 86400, 'randseed': 2**31 - 1, 'rwmixread': 100}
OPTION_TEXT = {'filename', 'rw', 'ioengine'}

def effective_options(global_opts, job_opts, expected):
    # Unknown options are rejected even when a job would override them: their
    # interaction with supported options is not part of this evidence schema.
    allowed = set(expected)
    scopes = []
    for opts in (global_opts, job_opts):
        require(isinstance(opts, dict) and set(opts) <= allowed, 'unsupported fio options')
        normalized = {}
        for key, value in opts.items():
            if key in OPTION_TEXT:
                require(type(value) is str and 0 < len(value) <= 4096, 'invalid fio option ' + key)
                normalized[key] = value
            else:
                require(key in OPTION_LIMITS and (type(value) is int or type(value) is str), 'invalid fio option ' + key)
                text = str(value)
                require(len(text) <= 19 and re.fullmatch(r'0|[1-9][0-9]*', text) is not None,
                        'invalid fio option ' + key)
                require(int(text) <= OPTION_LIMITS[key], 'invalid fio option ' + key)
                normalized[key] = text
        scopes.append(normalized)
    # fio job options override global options; all expected effective options
    # must be explicitly declared, rather than inferred from fio defaults.
    effective = {**scopes[0], **scopes[1]}
    require(effective == expected, 'job settings mismatch')
    return effective

def check_run(run, config, record, raw, raw_dir):
    require(record.get('run_id') == run['id'], 'run id mismatch')
    require(record.get('raw_identity') == run['raw_identity'], 'raw identity changed')
    require(bool(SHA.fullmatch(record.get('raw_sha256', ''))) and digest(raw) == record['raw_sha256'], 'raw hash mismatch')
    require(record.get('source') == config['sources'][run['server']], 'source mismatch')
    provenance = {k: config[k] for k in ('kernel', 'kernel_config_sha256', 'environment', 'fio_version', 'placement')}
    require(record.get('observed_provenance') == provenance, 'provenance mismatch')
    require(record.get('device_identity') == config['servers'][run['server']]['device_identity'], 'device identity changed')
    require(record.get('backing_identity') == config['servers'][run['server']]['backing_identity'], 'backing identity changed')
    require(json.dumps(record.get('observed_server'), sort_keys=True) ==
            json.dumps(run['server_declaration'], sort_keys=True), 'server declaration mismatch')
    require(record.get('exit_code') == 0 and type(record.get('exit_code')) is int, 'fio exit error')
    require(record.get('synthetic') is True or record.get('synthetic') is False, 'missing synthetic flag')
    start, end = stamp(record.get('start')), stamp(record.get('end'))
    require(end - start >= config['warmup_seconds'] + config['measurement_seconds'], 'run shorter than ramp and measurement')
    for name in ('before', 'after'):
        receipt = record.get('correctness', {}).get(name, {})
        require(bool(SHA.fullmatch(receipt.get('sha256', ''))), 'missing correctness receipt hash')
        expected_name = run['id'] + '.' + name + '.receipt.json'
        require(receipt.get('identity') == expected_name, 'receipt identity changed')
        data, raw_receipt = read_json(Path(raw_dir) / expected_name)
        require(digest(raw_receipt) == receipt['sha256'], 'receipt hash mismatch')
        require(isinstance(data, dict) and data.get('passed') is True and data.get('device_identity') == record['device_identity'] and data.get('run_id') == run['id'] and data.get('phase') == name, 'invalid correctness receipt')
        when = stamp(data.get('timestamp'))
        require(when <= start if name == 'before' else when >= end, 'receipt timing mismatch')
    fio = parse_json(raw, 'invalid fio JSON')
    require(isinstance(fio, dict) and fio.get('fio version') == config['fio_version'], 'fio version mismatch')
    global_opts = fio.get('global options', {})
    require(isinstance(global_opts, dict), 'invalid global options')
    jobs = fio.get('jobs')
    require(isinstance(jobs, list) and len(jobs) == len(run['workers']), 'missing or extra jobs')
    direction_names = ('read', 'write') if run['cell'][2] == 'randrw' else (('read',) if run['cell'][2] in ('read', 'randread') else ('write',))
    totals = {'iops': 0, 'bandwidth_bytes_per_second': 0}
    observed = []
    for job, worker in zip(jobs, run['workers']):
        require(isinstance(job, dict) and job.get('jobname') == worker['name'], 'job order/name mismatch')
        for flag in ('error', 'total_err', 'first_error'):
            if flag == 'error' or flag in job:
                require(type(job.get(flag)) is int and job[flag] == 0, 'fio job error: ' + flag)
        opts = job.get('job options', {})
        expected = {'filename': record['device_identity'], 'rw': run['cell'][2], 'bs': str(run['cell'][3]),
                    'iodepth': str(run['cell'][1]), 'offset': str(worker['offset']), 'size': str(worker['size']),
                    'ioengine': 'libaio', 'direct': '1', 'time_based': '1', 'ramp_time': '10', 'runtime': '60',
                    'randseed': str(config['seed'])}
        if run['cell'][2] == 'randrw':
            expected['rwmixread'] = '70'
        opts = effective_options(global_opts, opts, expected)
        depths = job.get('iodepth_level')
        require(isinstance(depths, dict) and depths and all(type(v) in (int, float) and math.isfinite(v) and v >= 0 for v in depths.values()), 'missing achieved depth')
        cpu = {'usr_cpu_percent': number(job.get('usr_cpu'), 'usr_cpu'), 'sys_cpu_percent': number(job.get('sys_cpu'), 'sys_cpu')}
        dirs = {}
        for name in direction_names:
            d = job.get(name, {})
            runtime = d.get('runtime')
            target_ms = config['measurement_seconds'] * 1000
            require(type(runtime) is int and target_ms - FIO_ROUNDING_MS <= runtime <= target_ms + FIO_ROUNDING_MS,
                    'fio measurement duration mismatch')
            require(runtime <= (end - start - config['warmup_seconds']) * 1000 + FIO_ROUNDING_MS,
                    'fio measurement outside run interval')
            iops, bw = metric(d, 'iops'), metric(d, 'bw')
            totals['iops'] += iops
            totals['bandwidth_bytes_per_second'] += bw
            dirs[name] = {'iops': iops, 'bandwidth_bytes_per_second': bw, 'latency_ns': latency(d, 'lat'), 'completion_latency_ns': latency(d, 'clat')}
        observed.append({'job': worker['name'], 'settings': opts, 'depth_percent': depths, 'cpu': cpu, 'directions': dirs})
    return {'run_id': run['id'], 'raw_sha256': record['raw_sha256'], 'raw_identity': run['raw_identity'],
            'synthetic': record['synthetic'], 'exit_code': 0, 'start': record['start'], 'end': record['end'],
            'totals': totals, 'jobs': observed}, (start, end)

def verify(manifest, records, raw_dir):
    require(isinstance(manifest, dict) and manifest.get('version') == 2, 'legacy or unsupported manifest: migrate to version 2 structured server declarations')
    require(json.dumps(manifest, sort_keys=True) == json.dumps(compile_manifest(manifest.get('config')), sort_keys=True),
            'manifest changed or invalid')
    require(isinstance(records, list) and len(records) <= MAX_RUNS, 'invalid records')
    by_id = {}
    for r in records:
        require(isinstance(r, dict) and isinstance(r.get('run_id'), str), 'invalid record')
        require(r['run_id'] not in by_id, 'duplicate record')
        by_id[r['run_id']] = r
    known = {r['id'] for r in manifest['runs']}
    require(set(by_id) <= known, 'unsupported or unknown run')
    values, errors, intervals, observations = {}, {}, {}, []
    unknown_interval = False
    for run in manifest['runs']:
        rid = run['id']
        if rid not in by_id:
            errors[rid] = 'missing record'
            continue
        try:
            start, end = stamp(by_id[rid].get('start')), stamp(by_id[rid].get('end'))
            require(end > start, 'invalid run interval')
            intervals[rid] = (start, end)
        except (Invalid, TypeError, AttributeError) as e:
            errors[rid] = str(e)
            unknown_interval = True
            continue
        try:
            # File names come only from the recompiled manifest, never the record.
            with open(Path(raw_dir) / run['raw_identity'], 'rb') as f:
                raw = f.read(MAX_INPUT + 1)
            require(len(raw) <= MAX_INPUT, 'raw input too large')
            obs = {'run_id': rid, 'raw_identity': by_id[rid].get('raw_identity'),
                   'claimed_raw_sha256': by_id[rid].get('raw_sha256'), 'actual_raw_sha256': digest(raw),
                   'exit_code': by_id[rid].get('exit_code'), 'requested': run['command_description'],
                   'observed_jobs': None}
            observations.append(obs)
            try:
                parsed = parse_json(raw, 'invalid fio JSON')
                if isinstance(parsed, dict) and isinstance(parsed.get('jobs'), list):
                    obs['observed_jobs'] = [{'jobname': j.get('jobname'), 'error': j.get('error'),
                                             'total_err': j.get('total_err'), 'first_error': j.get('first_error'),
                                             'settings': j.get('job options')} for j in parsed['jobs'] if isinstance(j, dict)]
            except (ValueError, UnicodeDecodeError, RecursionError):
                pass
            values[rid], _ = check_run(run, manifest['config'], by_id[rid], raw, raw_dir)
        except (Invalid, OSError, TypeError, KeyError, AttributeError) as e:
            errors[rid] = str(e)
    # Runs may not overlap anywhere in the experiment, including across cells.
    ordered = sorted((a, b, rid) for rid, (a, b) in intervals.items())
    for i, (start, end, rid) in enumerate(ordered):
        for other_start, other_end, other in ordered[i+1:]:
            if other_start >= end:
                break
            errors[rid] = errors[other] = 'overlapping runs'
    # Every supplied interval participates, even if its fio data is invalid.
    # A missing or unparseable interval cannot establish non-overlap at all.
    if unknown_interval:
        for rid in values:
            errors[rid] = 'another supplied run has unknown timing'
    present = [r['id'] for r in manifest['runs'] if r['id'] in intervals]
    for i, rid in enumerate(present):
        for other in present[i+1:]:
            if intervals[rid][1] > intervals[other][0]:
                errors.setdefault(rid, 'manifest run order mismatch')
                errors.setdefault(other, 'manifest run order mismatch')
    for rid in errors:
        values.pop(rid, None)
    pairs = []
    for r in manifest['runs']:
        if r['server'] != 'go-ublk':
            continue
        other = r['id'][:-len('go-ublk')] + 'ublksrv'
        if r['id'] in values and other in values:
            a, b = values[r['id']], values[other]
            if a['synthetic'] != b['synthetic']:
                errors[r['id']] = errors[other] = 'mixed synthetic and actual records'
                continue
            first, second = (r['id'], other) if r['order'] == 1 else (other, r['id'])
            if intervals[first][1] > intervals[second][0]:
                errors[r['id']] = errors[other] = 'run order mismatch'
                continue
            if any(b['totals'][k] == 0 for k in b['totals']):
                errors[r['id']] = errors[other] = 'zero denominator'
                continue
            latency_ratios = []
            for aj, bj in zip(a['jobs'], b['jobs']):
                directions = {}
                for name in aj['directions']:
                    directions[name] = {}
                    for metric_name in ('latency_ns', 'completion_latency_ns'):
                        av, bv = aj['directions'][name][metric_name], bj['directions'][name][metric_name]
                        directions[name][metric_name] = {p: (av[p] / bv[p] if bv[p] else None) for p in av}
                latency_ratios.append({'job': aj['job'], 'directions': directions})
            pairs.append({'go_run': r['id'], 'ublksrv_run': other, 'synthetic': a['synthetic'],
                          'ratios_go_over_ublksrv': {k: a['totals'][k]/b['totals'][k] for k in b['totals']},
                          'per_job_latency_ratios_go_over_ublksrv': latency_ratios})
    for rid in errors:
        values.pop(rid, None)
    return {'measured': any(not v['synthetic'] for v in values.values()), 'runs': list(values.values()), 'pairs': pairs,
            'errors': errors, 'observations': observations, 'unsupported': manifest['unsupported'], 'complete': not errors}

def demo_config():
    contract = {'version': 1, 'backend': 'file', 'copy_mode': 'copy', 'queue_count': 1,
                'queue_depth': 128, 'logical_block_bytes': 512, 'physical_block_bytes': 4096,
                'capacity_bytes': 131072, 'features': {k: False for k in FEATURES}}
    return {'version': 2, 'sources': {'go-ublk': 'a'*40, 'ublksrv': 'b'*40}, 'kernel': 'synthetic-kernel',
            'kernel_config_sha256': 'c'*64, 'environment': 'synthetic-guest', 'fio_version': 'fio-synthetic',
            'placement': 'synthetic-disjoint-cpus',
            'servers': {s: {'declarations': [{'argv': ['synthetic-' + s], 'contract': dict(contract, features=dict(contract['features']))}],
                            'device_identity': 'synthetic-device-'+s, 'backing_identity': 'synthetic-backing-'+s} for s in SERVERS},
            'queues': [1], 'depths': [1], 'profiles': [['randread', 4096]], 'repeats': 1,
            'size_bytes': 131072, 'seed': 42, 'warmup_seconds': 10, 'measurement_seconds': 60, 'unsupported': []}

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='action', required=True)
    p = sub.add_parser('compile'); p.add_argument('config')
    p = sub.add_parser('verify'); p.add_argument('manifest'); p.add_argument('records'); p.add_argument('raw_dir')
    sub.add_parser('demo')
    args = parser.parse_args()
    try:
        if args.action == 'compile':
            result = compile_manifest(read_json(args.config)[0])
        elif args.action == 'verify':
            result = verify(read_json(args.manifest)[0], read_json(args.records)[0], args.raw_dir)
        else:
            result = {'synthetic': True, 'measured': False, 'real_measurements': [], 'manifest': compile_manifest(demo_config())}
        print(json.dumps(result, indent=2, sort_keys=True, allow_nan=False))
        return 1 if args.action == 'verify' and not result['complete'] else 0
    except (Invalid, OSError, TypeError, KeyError, AttributeError) as e:
        print('invalid: ' + str(e), file=sys.stderr)
        return 2

if __name__ == '__main__':
    sys.exit(main())
