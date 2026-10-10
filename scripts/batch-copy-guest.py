#!/usr/bin/env python3
"""Local dry run or a single guarded cohort on a preconfigured disposable guest."""
import argparse
import fcntl
import importlib.util
import json
import math
import os
from pathlib import Path
import platform
import re
import shlex
import signal
import shutil
import secrets
import socket
import stat
import subprocess
import sys
import time

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location('batch_copy_plan', ROOT / 'scripts/batch-copy-plan.py')
planner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(planner)


def save(path, value):
    Path(path).write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def under(path, directory=ROOT):
    result = Path(path).resolve()
    result.relative_to(Path(directory).resolve())
    return result


def read_plan(path):
    data = json.loads(Path(path).read_text())
    if data.get('schema') != 1 or data.get('rounds', 0) < 3 or data['rounds'] > 10:
        raise ValueError('invalid plan schema or rounds')
    if data['manifest'] != json.loads(planner.MANIFEST.read_text()):
        raise ValueError('manifest changed')
    if not isinstance(data.get('cohorts'), list) or not data['cohorts']:
        raise ValueError('empty cohorts')
    ids = set()
    for c in data['cohorts']:
        g, b = c['geometry'], c['variants']['B']
        if c['group'] not in ('G4', 'G7') or c['kernel_series'] not in ('7.0', '7.1', '7.2', '7.3'):
            raise ValueError('unsupported group/kernel')
        if g['queues'] not in (1, 2, 4) or g['depth'] not in (1, 32, 64, 128):
            raise ValueError('unsupported geometry')
        if c['group'] == 'G4':
            if g['block_bytes'] != 4096 or g['rw'] != 'randread' or g['fio_depth'] not in (1, g['depth']):
                raise ValueError('changed G4 workload')
            mode = 'batch'
        else:
            if g['block_bytes'] not in (131072, 262144) or g['rw'] not in ('read', 'write', 'randrw') or g['fio_depth'] != min(g['depth'], 8):
                raise ValueError('changed G7 workload')
            mode = 'brd' if b['backend'] == 'brd' else b['copy']
            if mode not in ('user', 'zero', 'brd'):
                raise ValueError('unsupported G7 mode')
        expected = planner.make_cohort(c['group'], c['kernel_series'], c['variants']['A']['backend'],
                                      g['queues'], g['depth'], g['block_bytes'], g['rw'], g['fio_depth'], mode)
        expected['schedule'] = planner.schedule(expected, data['rounds'])
        if c != expected or c['id'] in ids:
            raise ValueError('changed cohort or schedule')
        ids.add(c['id'])
    return data


def verify_sources(plan, *, clean=True):
    provenance = plan['provenance']
    if planner.git('rev-parse', 'HEAD') != provenance['head']:
        raise ValueError('source HEAD changed')
    if clean and planner.git('status', '--porcelain'):
        raise ValueError('guest source tree is dirty')
    for path, sha in provenance['sources'].items():
        actual = under(ROOT / path)
        if not actual.is_file() or planner.digest(actual) != sha:
            raise ValueError(f'source hash changed: {path}')
    actual = planner.provenance('.scratch/vm-bin')
    if actual['tree_sha256'] != provenance['tree_sha256']:
        raise ValueError('source inventory changed')
    for binary in provenance['binaries'].values():
        path = under(ROOT / binary['path'])
        if not binary['sha256'] or not path.is_file() or planner.digest(path) != binary['sha256']:
            raise ValueError(f'binary hash missing or changed: {path}')
        if not os.access(path, os.X_OK):
            raise ValueError(f'non-executable binary: {path}')
    dependency = plan['dependency']['final_wave3_dispatch_head']
    if not re.fullmatch('[0-9a-f]{40}', dependency):
        raise ValueError('final wave-3 dispatch head REQUIRED-UNRUN')
    subprocess.run(['git', '-C', str(ROOT), 'merge-base', '--is-ancestor', dependency, provenance['head']], check=True)


def marker_check(marker, plan, *, hostname, kernel, guest_kind):
    p = plan['provenance']
    if marker.get('schema') != 1 or marker.get('disposable_ublk_guest') is not True or marker.get('production') is not False:
        raise ValueError('explicit non-production disposable guest marker required')
    if marker.get('hostname') != hostname or marker.get('kernel_release') != kernel:
        raise ValueError('marker does not identify this exact host/kernel')
    if not guest_kind or guest_kind == 'none' or not marker.get('guest_id'):
        raise ValueError('detected VM and disposable guest identity required')
    if marker.get('source_head') != p['head'] or marker.get('tree_sha256') != p['tree_sha256']:
        raise ValueError('marker source hashes changed')
    expected = {k: v['sha256'] for k, v in p['binaries'].items()}
    if marker.get('binary_sha256') != expected or None in expected.values():
        raise ValueError('marker binary hashes changed')
    if marker.get('dispatch_head') != plan['dependency']['final_wave3_dispatch_head']:
        raise ValueError('marker dispatch dependency changed')
    quiet = marker.get('quiet_window', {})
    if quiet.get('confirmed') is not True or not quiet.get('physical_core_note'):
        raise ValueError('physical host quiet-window attestation required; runner never changes affinity')


def signal_owned(request_path, pid, operation):
    identity = json.loads((Path(request_path).parent / 'identity.json').read_text())
    if pid != identity['pid']:
        raise ValueError('refusing unrelated PID')
    try:
        descriptor = os.pidfd_open(pid)
    except ProcessLookupError:
        return False
    try:
        try:
            assert_identity(pid, identity['binary'], identity['start_ticks'])
        except (FileNotFoundError, ProcessLookupError):
            return False
        if proc_stat(pid)['state'] == 'Z':
            return False
        if operation == '-0':
            return True
        if operation != '-INT':
            raise ValueError('cleanup signals only SIGINT to owned server')
        signal.pidfd_send_signal(descriptor, signal.SIGINT)
        return True
    finally:
        os.close(descriptor)


def proc_stat(pid):
    text = Path(f'/proc/{pid}/stat').read_text()
    fields = text[text.rindex(')') + 2:].split()
    return {'user_ticks': int(fields[11]), 'system_ticks': int(fields[12]), 'start_ticks': int(fields[19]),
            'state': fields[0], 'ppid': int(fields[1])}


def process_snapshot(pid):
    result = proc_stat(pid)
    text = Path(f'/proc/{pid}/status').read_text()
    for name, key in (('VmRSS', 'rss_bytes'), ('VmHWM', 'hwm_bytes')):
        match = re.search(rf'^{name}:\s+(\d+) kB$', text, re.M)
        if not match:
            raise ValueError(f'actual server {name} unavailable')
        result[key] = int(match[1]) * 1024
    result['cpu_affinity'] = sorted(os.sched_getaffinity(pid))
    result['thread_affinities'] = {}
    for task in Path(f'/proc/{pid}/task').iterdir():
        try:
            result['thread_affinities'][task.name] = sorted(os.sched_getaffinity(int(task.name)))
        except ProcessLookupError:
            pass
    result['exe'] = str(Path(f'/proc/{pid}/exe').resolve(strict=True))
    result['monotonic_ns'] = time.monotonic_ns()
    return result


def assert_identity(pid, executable, start_ticks):
    if Path(f'/proc/{pid}').exists():
        current = proc_stat(pid)
        if current['start_ticks'] != start_ticks:
            raise ValueError('refusing signal/reap for changed process identity')
        if current['state'] != 'Z' and str(Path(f'/proc/{pid}/exe').resolve(strict=True)) != str(Path(executable).resolve()):
            raise ValueError('refusing signal/reap for changed executable')


def owned_device(pid, executable, log):
    """Announced ID must agree with the private process's open character fd."""
    assert_identity(pid, executable, proc_stat(pid)['start_ticks'])
    ids = set()
    for fd in Path(f'/proc/{pid}/fd').iterdir():
        try:
            match = re.fullmatch('/dev/ublkc([0-9]+)', os.readlink(fd))
            if match:
                ids.add(match[1])
        except FileNotFoundError:
            pass
    if len(ids) != 1:
        raise ValueError('owned character device not proven')
    device_id = next(iter(ids))
    announced = re.findall(r'^Device created:\s+(/dev/ublkb[0-9]+)\s*$', Path(log).read_text(), re.M)
    if announced and announced[-1] != f'/dev/ublkb{device_id}':
        raise ValueError('announced device differs from private character fd')
    return f'/dev/ublkb{device_id}'


def cgroup_snapshot(marker, controller_pid):
    path = marker.get('cpu_cgroup')
    if not path:
        return None
    path = under(path, '/sys/fs/cgroup')
    if path == Path('/sys/fs/cgroup') or marker.get('cpu_cgroup_exclusive') is not True:
        raise ValueError('kernel CPU accounting requires a pre-staged exclusive non-root cgroup')
    membership = Path('/proc/self/cgroup').read_text().strip().removeprefix('0::')
    if path != Path('/sys/fs/cgroup' + membership):
        raise ValueError('accounting cgroup differs from current inherited cgroup')
    if any(p.is_dir() for p in path.iterdir()):
        raise ValueError('accounting cgroup must be a dedicated leaf')
    ancestors = {controller_pid}
    current = controller_pid
    while current > 1:
        current = proc_stat(current)['ppid']
        ancestors.add(current)
    ancestors.discard(1)
    ancestors.discard(0)
    for text in (path / 'cgroup.procs').read_text().split():
        current = int(text)
        visited = set()
        while current != controller_pid and int(text) not in ancestors and current > 1 and current not in visited:
            visited.add(current)
            try:
                current = proc_stat(current)['ppid']
            except FileNotFoundError:
                current = controller_pid  # An already-exited member contributes no future CPU.
        if current != controller_pid and int(text) not in ancestors:
            raise ValueError('unrelated process in CPU-accounting cgroup')
    counters = {line.split()[0]: int(line.split()[1]) for line in (path / 'cpu.stat').read_text().splitlines()}
    return {'path': str(path), 'counters': counters, 'monotonic_ns': time.monotonic_ns()}


def block_metrics(cpu):
    before = [int(n) for n in cpu['block_before'].split()]
    after = [int(n) for n in cpu['block_after'].split()]
    if min(len(before), len(after)) < 11 or any(n < 0 for n in before + after):
        raise ValueError('invalid block-layer completion counters')
    deltas = [after[i] - before[i] for i in (0, 2, 4, 6)]
    if min(deltas) < 0:
        raise ValueError('block device counters reset/replaced')
    return dict(zip(('kernel_read_completions', 'kernel_read_bytes', 'kernel_write_completions', 'kernel_write_bytes'),
                    (deltas[0], deltas[1]*512, deltas[2], deltas[3]*512)))


def accounted_metrics(metrics, cpu, variant):
    metrics = dict(metrics)
    before, after = cpu['before'], cpu['after']
    server_user_ns = server_system_ns = 0
    if before:
        if before['start_ticks'] != after['start_ticks'] or before['exe'] != after['exe']:
            raise ValueError('server identity changed during measurement')
        scale = 1e9 / cpu['clock_ticks']
        server_user_ns = (after['user_ticks'] - before['user_ticks']) * scale
        server_system_ns = (after['system_ticks'] - before['system_ticks']) * scale
        if min(server_user_ns, server_system_ns) < 0:
            raise ValueError('server CPU ticks decreased')
    kernel_ns = residual_ns = None
    cg_before, cg_after = cpu.get('cgroup_before'), cpu.get('cgroup_after')
    if bool(cg_before) != bool(cg_after):
        raise ValueError('incomplete kernel CPU interval')
    if cg_before:
        if cg_before['path'] != cg_after['path'] or cg_after['monotonic_ns'] <= cg_before['monotonic_ns']:
            raise ValueError('changed kernel CPU cgroup/interval')
        deltas = {k: cg_after['counters'][k] - cg_before['counters'][k] for k in ('usage_usec', 'user_usec', 'system_usec')}
        if min(deltas.values()) < 0:
            raise ValueError('kernel CPU counters decreased')
        residual_ns = deltas['system_usec']*1000 - metrics['fio_system_ns'] - server_system_ns
        kernel_ns = max(0, residual_ns)
        expected_scope = 'fio worker + server + residual kernel in pre-staged exclusive cgroup'
    else:
        expected_scope = 'fio worker + server process; kernel CPU unmeasured'
    if cpu['scope'] != expected_scope or cpu['kernel_attributed_ns'] != kernel_ns:
        raise ValueError('CPU scope/attribution differs from interval evidence')
    server_ns = server_user_ns + server_system_ns
    metrics.update(server_cpu_ns=server_ns, kernel_cpu_ns=kernel_ns, raw_kernel_residual_ns=residual_ns,
                   cpu_ns_io=(server_ns + metrics['fio_user_ns'] + metrics['fio_system_ns'] + (kernel_ns or 0)) / metrics['ios'],
                   cpu_scope=expected_scope, rss_before_bytes=before['rss_bytes'] if before else None,
                   rss_after_bytes=after['rss_bytes'] if after else None,
                   server_peak_rss_bytes=after['hwm_bytes'] if after else None,
                   logical_transport_copy_bytes=None if variant['backend'] == 'brd' else metrics['io_bytes'] if variant['copy'] != 'zero' else 0,
                   backend_transfer_bytes=metrics['io_bytes'], measured_memcpy_bytes=None, copy_bytes_status='logical_estimate',
                   **block_metrics(cpu))
    return metrics


def assert_device_receipt(receipt, pid):
    device = receipt['device']
    if not re.fullmatch('/dev/(ublkb|ram)[0-9]+', device) or not stat.S_ISBLK(Path(device).stat().st_mode):
        raise ValueError('refusing I/O to an unowned/non-block path')
    if pid:
        info = receipt['info']
        char = Path(f"/dev/ublkc{info['ID']}")
        registration = Path(f"/sys/class/ublk-char/ublkc{info['ID']}")
        if char.stat().st_ino != receipt['char_inode'] or registration.stat().st_ino != receipt['registration_inode']:
            raise ValueError('owned device identity changed before I/O')
        assert_identity(pid, receipt['exe'], receipt['start_ticks'])
    else:
        if Path(device).stat().st_rdev != receipt['brd']['rdev']:
            raise ValueError('brd device identity changed before I/O')
    expected_sequence = receipt['diskseq'] if pid else receipt['brd']['diskseq']
    if Path(f'/sys/class/block/{Path(device).name}/diskseq').read_text().strip() != expected_sequence:
        raise ValueError('owned device replaced before I/O')
    major_minor = f'{os.major(Path(device).stat().st_rdev)}:{os.minor(Path(device).stat().st_rdev)}'
    if any(line.split()[2] == major_minor for line in Path('/proc/self/mountinfo').read_text().splitlines()):
        raise ValueError('refusing I/O to mounted device')
    if list(Path(f'/sys/class/block/{Path(device).name}/holders').iterdir()):
        raise ValueError('refusing I/O to device with holders')


def parse_perf(text):
    """strace -f -c is diagnostic only; io_uring_enter != total syscalls."""
    counts = {}
    for line in text.splitlines():
        fields = line.split()
        if len(fields) in (5, 6) and re.fullmatch(r'[0-9]+', fields[3]) and re.fullmatch(r'[a-z_][a-z_0-9]*', fields[-1]):
            if fields[-1] != 'total':
                counts[fields[-1]] = int(fields[3])
    if not counts or counts.get('io_uring_enter', 0) <= 0:
        raise ValueError('syscall profile missing io_uring_enter counter')
    calls = [tuple(map(int, match)) for match in re.findall(r'io_uring_enter\(\d+, (\d+), (\d+),', text)]
    if not calls:
        raise ValueError('missing io_uring_enter argument trace')
    submits = {}
    for n, _ in calls:
        submits[str(n)] = submits.get(str(n), 0) + 1
    return {'syscalls': sum(counts.values()), 'io_uring_enter': counts['io_uring_enter'], 'counts': counts,
            'enter_trace_calls': len(calls), 'submitted_sqe_histogram': submits,
            'submitted_sqes': sum(n for n, _ in calls), 'wait_calls': sum(wait > 0 for _, wait in calls),
            'scope': 'server syscalls only; SQEs per enter observed, engine loop round count uninstrumented'}


def fio_metrics(data, geometry):
    jobs = data.get('jobs', [])
    if len(jobs) != geometry['fio_jobs']:
        raise ValueError('fio job count differs')
    hist = {}
    ios = io_bytes = read_ios = write_ios = 0
    fio_user_ns = fio_system_ns = 0.0
    elapsed_ns = 0
    for job in jobs:
        if job.get('error') != 0:
            raise ValueError('fio I/O error')
        runtime_ns = float(job['job_runtime']) * 1e6
        if not math.isfinite(runtime_ns) or runtime_ns <= 0:
            raise ValueError('invalid fio runtime')
        elapsed_ns = max(elapsed_ns, runtime_ns)
        fio_user_ns += runtime_ns * float(job['usr_cpu']) / 100
        fio_system_ns += runtime_ns * float(job['sys_cpu']) / 100
        job_ios = 0
        for direction in ('read', 'write'):
            stream = job[direction]
            n, size = stream['total_ios'], stream['io_bytes']
            if type(n) is not int or type(size) is not int or n < 0 or size != n * geometry['block_bytes']:
                raise ValueError('invalid actual I/O bytes/counts or split fixture')
            job_ios += n
            ios += n
            io_bytes += size
            if direction == 'read':
                read_ios += n
            else:
                write_ios += n
            if n:
                latency = stream.get('clat_ns', {})
                bins = latency.get('bins', {})
                if latency.get('N') != n or not bins or sum(bins.values()) != n:
                    raise ValueError('missing/incomplete completion-latency histogram; lat_ns is not clat_ns')
                for value, count in bins.items():
                    if not re.fullmatch('[0-9]+', value) or type(count) is not int or count < 0:
                        raise ValueError('invalid completion histogram')
                    hist[int(value)] = hist.get(int(value), 0) + count
        if job_ios != geometry['number_ios_per_job']:
            raise ValueError('fixed completion budget incomplete; timeout is not a sample')
    if not ios or geometry['read_percent'] == 100 and write_ios or geometry['read_percent'] == 0 and read_ios:
        raise ValueError('actual direction does not match workload')
    if not math.isfinite(fio_user_ns + fio_system_ns) or min(fio_user_ns, fio_system_ns) < 0:
        raise ValueError('invalid fio CPU')
    def quantile(p):
        rank = math.ceil(ios * p)
        count = 0
        for value in sorted(hist):
            count += hist[value]
            if count >= rank:
                return value
        raise ValueError('incomplete pooled histogram')
    return {'ios': ios, 'io_bytes': io_bytes, 'read_ios': read_ios, 'write_ios': write_ios,
            'read_percent_actual': 100 * read_ios / ios,
            'bandwidth_bytes_s': io_bytes * 1e9 / elapsed_ns,
            'iops': ios * 1e9 / elapsed_ns,
            'clat_p50_ns': quantile(.5), 'clat_p99_ns': quantile(.99), 'clat_p999_ns': quantile(.999),
            'fio_user_ns': fio_user_ns, 'fio_system_ns': fio_system_ns,
            'latency_type': 'fio_completion_clat', 'fio_elapsed_ns': elapsed_ns}


def fio_command(device, geometry, output, *, stage='timed'):
    g = geometry
    args = ['fio', '--name=batch-copy', f'--filename={device}', f"--size={g['size_bytes']}",
            '--ioengine=io_uring', '--direct=1', '--thread=1', '--group_reporting=0',
            '--allow_file_create=0', '--exitall_on_error=1',
            '--output-format=json+', f'--output={output}', '--clat_percentiles=1',
            '--percentile_list=50:99:99.9', '--eta=never']
    if stage == 'precondition':
        return args + ['--rw=write', '--bs=128k', '--iodepth=8', '--numjobs=1',
                       '--verify=crc32c', '--do_verify=1', '--verify_fatal=1', '--verify_pattern=0x5a']
    if stage == 'postverify':
        return args + ['--rw=read', '--bs=128k', '--iodepth=8', '--numjobs=1',
                       '--verify=crc32c', '--verify_only=1', '--verify_fatal=1', '--verify_pattern=0x5a']
    args += [f"--rw={g['rw']}", f"--bs={g['block_bytes']}", f"--iodepth={g['fio_depth']}",
             f"--numjobs={g['fio_jobs']}", f"--randseed={g['seed']}", '--randrepeat=1', '--norandommap=1']
    if g['rw'] == 'randrw':
        args += [f"--rwmixread={g['read_percent']}"]
    if stage == 'warmup':
        return args + ['--runtime=3', '--time_based=1']
    return args + [f"--number_ios={g['number_ios_per_job']}", '--runtime=110', '--time_based=0']


def run_fio(command, directory, name, deadline, receipt, pid):
    assert_device_receipt(receipt, pid)
    remaining = min(120, deadline - time.monotonic())
    if remaining <= 0:
        raise TimeoutError('cohort deadline exhausted')
    with (directory / f'{name}.log').open('w') as log:
        subprocess.run(command, stdout=log, stderr=subprocess.STDOUT, timeout=remaining, check=True)


def correctness(data, size, *, post=False):
    jobs = data.get('jobs', [])
    if len(jobs) != 1 or jobs[0].get('error') != 0:
        raise ValueError('correctness verification failed')
    job = jobs[0]
    if job.get('read', {}).get('io_bytes') != size or not post and job.get('write', {}).get('io_bytes') != size:
        raise ValueError('full-device preconditioning/readback incomplete')
    return {'status': 'passed', 'write_bytes': 0 if post else size, 'verified_bytes': size,
            'method': 'fio CRC32C full-device write/readback',
            'scope': 'independent full-device fixture; timed write content not checked by this receipt'}


def oracle_command(binary, device, manifest):
    c = manifest['correctness_oracle']
    return [str(binary), '-device', device, '-workers', str(c['workers']),
            '-duration', f"{c['duration_seconds']}s", '-maxio', str(c['max_io_bytes']),
            '-direct', '-seed', str(c['seed']), '-size', str(c['size_bytes'])]


def oracle_receipt(text, manifest):
    c = manifest['correctness_oracle']
    match = re.search(r'^PASS: ([0-9]+) random ops, final full-device read-back byte-exact \(seed=([0-9]+)\)$', text, re.M)
    if not match or int(match[1]) <= 0 or int(match[2]) != c['seed']:
        raise ValueError('byte-exact oracle missing PASS, random ops or exact seed')
    return {'status': 'passed', 'random_ops': int(match[1]), **c}


def run_oracle(request, directory, stage, device, receipt, pid):
    binary = under(ROOT / request['plan']['provenance']['binaries']['verify']['path'])
    command = oracle_command(binary, device, request['plan']['manifest'])
    assert_device_receipt(receipt, pid)
    remaining = min(30, request['deadline_monotonic'] - time.monotonic())
    if remaining <= 0:
        raise TimeoutError('deadline before correctness oracle')
    log_path = directory / f'{stage}.oracle.log'
    with log_path.open('w') as log:
        subprocess.run(command, stdout=log, stderr=subprocess.STDOUT, timeout=remaining, check=True)
    return oracle_receipt(log_path.read_text(), request['plan']['manifest']), command


def worker(request_path, device, pid, info_path):
    request = json.loads(Path(request_path).read_text())
    directory = Path(request_path).parent
    g, v = dict(request['cohort']['geometry']), request['variant']
    g['number_ios_per_job'] = request['entry']['number_ios_per_job']
    deadline = request['deadline_monotonic']
    pid = int(pid) if pid else None
    under(info_path, directory)
    receipt = json.loads(Path(info_path).read_text())
    if device != receipt['device']:
        raise ValueError('worker device differs from ownership receipt')
    if v['backend'] != 'brd':
        info = receipt['info']
        if info['NumQueues'] != g['queues'] or info['QueueDepth'] != g['depth'] or info['MaxIOSize'] < g['block_bytes'] or info['ServerPID'] != pid or info['State'] != 'live':
            raise ValueError('negotiated geometry/state/PID mismatch')
        bits = request['plan']['manifest']['feature_bits']
        required = sum(bits[k] for k in v['requires'])
        if info['Features'] & required != required:
            raise ValueError('negotiated mode missing; refusing fallback')
        if bool(info['Features'] & bits['USER_COPY']) != (v['copy'] == 'user') or bool(info['Features'] & bits['SUPPORT_ZERO_COPY']) != (v['copy'] == 'zero') or bool(info['Features'] & bits['BATCH_IO']) != (v['protocol'] == 'batch'):
            raise ValueError('negotiated mode differs')
    oracle_before, oracle_before_command = run_oracle(request, directory, 'before', device, receipt, pid)
    commands = {'oracle_before': oracle_before_command}
    for stage in ('precondition', 'warmup'):
        output = directory / f'{stage}.fio.json'
        command = fio_command(device, g, output, stage=stage)
        commands[stage] = command
        run_fio(command, directory, stage, deadline, receipt, pid)
    precondition = correctness(json.loads((directory / 'precondition.fio.json').read_text()), g['size_bytes'])
    cgroup_before = cgroup_snapshot(request['marker'], request['controller_pid'])
    before = process_snapshot(pid) if pid else None
    block_before = Path(f'/sys/class/block/{Path(device).name}/stat').read_text()
    if before and any(set(mask) - set(request['marker']['cpu_affinity']) for mask in before['thread_affinities'].values()):
        raise ValueError('server thread escaped disclosed CPU budget')
    cpu = {'before': before, 'clock_ticks': os.sysconf('SC_CLK_TCK'), 'kernel_attributed_ns': None,
           'scope': 'fio worker + server process; kernel CPU unmeasured', 'affinity': sorted(os.sched_getaffinity(0)),
           'cgroup_before': cgroup_before}
    profile = None
    phase = request['entry']['phase']
    collector = None
    if phase == 'profile':
        if pid is None:
            raise ValueError('brd syscall attachment has no server; explicitly unsupported profile')
        collector_log = (directory / 'strace.log').open('w')
        collector = subprocess.Popen(['strace', '-f', '-qq', '-C', '-p', str(pid), '-o', str(directory / 'syscalls.txt')],
                                     stdout=collector_log, stderr=subprocess.STDOUT)
        # Confirm attach before fio. Startup allowance is bounded and outside timing.
        attach_deadline = min(time.monotonic() + 5, deadline)
        while time.monotonic() < attach_deadline:
            tracer = re.search(r'^TracerPid:\s+(\d+)', Path(f'/proc/{pid}/status').read_text(), re.M)
            if tracer and int(tracer[1]) == collector.pid:
                break
            if collector.poll() is not None:
                raise ValueError('strace failed to attach')
            time.sleep(.05)
        else:
            collector.terminate()
            collector.wait(timeout=5)
            raise ValueError('strace attachment deadline')
    output = directory / 'timed.fio.json'
    commands['timed'] = fio_command(device, g, output)
    try:
        run_fio(commands['timed'], directory, 'timed', deadline, receipt, pid)
    finally:
        if collector:
            collector.send_signal(signal.SIGINT)
            collector.wait(timeout=10)
            collector_log.close()
    after = process_snapshot(pid) if pid else None
    if after and any(set(mask) - set(request['marker']['cpu_affinity']) for mask in after['thread_affinities'].values()):
        raise ValueError('server thread escaped disclosed CPU budget')
    cpu['cgroup_after'] = cgroup_snapshot(request['marker'], request['controller_pid'])
    cpu.update(after=after, block_before=block_before,
               block_after=Path(f'/sys/class/block/{Path(device).name}/stat').read_text())
    metrics = fio_metrics(json.loads(output.read_text()), g)
    if cgroup_before:
        server_system_ns = (after['system_ticks'] - before['system_ticks'])*1e9/cpu['clock_ticks'] if before else 0
        delta_system_ns = (cpu['cgroup_after']['counters']['system_usec'] - cgroup_before['counters']['system_usec'])*1000
        cpu['kernel_attributed_ns'] = max(0, delta_system_ns - metrics['fio_system_ns'] - server_system_ns)
        cpu['scope'] = 'fio worker + server + residual kernel in pre-staged exclusive cgroup'
    metrics = accounted_metrics(metrics, cpu, v)
    if phase == 'profile':
        profile = parse_perf((directory / 'syscalls.txt').read_text())
        profile.update(syscalls_per_io=profile['syscalls'] / metrics['ios'],
                       io_uring_enter_per_io=profile['io_uring_enter'] / metrics['ios'])
    oracle_after, commands['oracle_after'] = run_oracle(request, directory, 'after', device, receipt, pid)
    # Writes in timed/warmup passes replace CRC headers. Re-seed and verify AFTER
    # every trial, rather than claiming an earlier readback verifies later writes.
    command = fio_command(device, g, directory / 'postcondition.fio.json', stage='precondition')
    commands['postcondition'] = command
    run_fio(command, directory, 'postcondition', deadline, receipt, pid)
    postcondition = correctness(json.loads((directory / 'postcondition.fio.json').read_text()), g['size_bytes'])
    save(directory / 'cpu.json', cpu)
    save(directory / 'measurement.json', {'metrics': metrics, 'profile': profile,
                                         'precondition': precondition, 'postcondition': postcondition,
                                         'oracle_before': oracle_before, 'oracle_after': oracle_after,
                                         'oracle_binary_sha256': planner.digest(under(ROOT / request['plan']['provenance']['binaries']['verify']['path'])),
                                         'commands': commands, 'effective_geometry': receipt['effective_geometry'],
                                         'device_receipt': receipt})


def cleanup_function():
    # Reuse the exact tested owned-ID cleanup. Do not edit wave-3's harness.
    source = (ROOT / 'scripts/perf-profile.sh').read_text()
    return source[source.index('stop_server() {'):source.index('\ncleanup() {')]


def lifecycle_script():
    return '''#!/usr/bin/env bash
set -euo pipefail
binary=$1; request=$2; log=$3; backing=$4; shift 4
helper=''' + shlex.quote(str(ROOT / 'scripts/batch-copy-guest.py')) + '''
server_pid=""; device=""; server_stuck=0
kill() { python3 -B "$helper" --signal-owned "$request" "$2" "$1"; }
timeout() {
    if [[ ${2:-} == "$binary" && ${3:-} == -del ]]; then
        python3 -B "$helper" --verify-reap "$request" "${4:-}" || return 1
    fi
    command timeout "$@"
}
''' + cleanup_function() + '''
cleanup_trial() {
    status=$?
    trap - EXIT INT TERM
    if [[ -n $server_pid ]]; then
        recovered=$(python3 -B "$helper" --cleanup-device "$request" "$server_pid") || status=1
        if [[ -n $recovered ]]; then device=$recovered; fi
        if ! python3 -B "$helper" --verify-owned "$request" "$server_pid" "$device"; then
            server_stuck=1; status=1
        elif ! stop_server; then status=1; fi
    fi
    if ! python3 -B "$helper" --cleanup-receipt "$request" "$status" "$server_stuck"; then status=1; fi
    exit "$status"
}
trap cleanup_trial EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
"$binary" "$@" > "$log" 2>&1 &
server_pid=$!
device=$(python3 -B "$helper" --await-owned "$request" "$server_pid" "$log")
python3 -B "$helper" --trial-worker "$request" "$device" "$server_pid" "$(dirname "$request")/device.json"
'''


def await_owned(request_path, pid, log):
    request = json.loads(Path(request_path).read_text())
    binary = request['binary']
    deadline = min(time.monotonic() + 10, request['deadline_monotonic'])
    identity = proc_stat(pid)['start_ticks']
    directory = Path(request_path).parent
    save(directory / 'identity.json', {'pid': pid, 'start_ticks': identity, 'binary': binary})
    while time.monotonic() < deadline:
        assert_identity(pid, binary, identity)
        if not Path(f'/proc/{pid}').exists():
            raise ValueError('server exited during startup')
        text = Path(log).read_text()
        if re.search(r'^Device created:', text, re.M) and re.search(r'^Measurement:', text, re.M):
            device = owned_device(pid, binary, log)
            info = json.loads(re.findall(r'^Measurement: (.+)$', text, re.M)[-1])
            if not stat.S_ISBLK(Path(device).stat().st_mode):
                raise ValueError('owned device is not a block device')
            char = Path(f"/dev/ublkc{info['ID']}")
            receipt = {'device': device, 'info': info, 'char_inode': char.stat().st_ino,
                       'exe': binary, 'start_ticks': identity,
                       'diskseq': Path(f'/sys/class/block/{Path(device).name}/diskseq').read_text().strip(),
                       'registration_inode': Path(f"/sys/class/ublk-char/ublkc{info['ID']}").stat().st_ino,
                       'effective_geometry': {'queues': info['NumQueues'], 'depth': info['QueueDepth'],
                                              'max_io_bytes': info['MaxIOSize'], 'size_bytes': int(subprocess.check_output(['blockdev', '--getsize64', device], text=True))}}
            save(directory / 'device.json', receipt)
            print(device)
            return
        time.sleep(.05)
    raise ValueError('owned-device startup timeout')


def recover_cleanup_device(request_path, pid):
    directory = Path(request_path).parent
    receipt_path = directory / 'device.json'
    if receipt_path.exists():
        print(json.loads(receipt_path.read_text())['device'])
        return
    identity_path = directory / 'identity.json'
    if not identity_path.exists():
        raise ValueError('no startup identity; cannot prove ownership')
    identity = json.loads(identity_path.read_text())
    assert_identity(pid, identity['binary'], identity['start_ticks'])
    if Path(f'/proc/{pid}').exists():
        try:
            device = owned_device(pid, identity['binary'], directory / 'server.log')
        except ValueError:
            if list(Path('/sys/class/ublk-char').glob('ublkc*')):
                raise
            return
        device_id = int(re.fullmatch('/dev/ublkb([0-9]+)', device)[1])
        disk = Path(f'/sys/class/block/{Path(device).name}/diskseq')
        registration = Path(f'/sys/class/ublk-char/ublkc{device_id}')
        save(receipt_path, {'device': device, 'info': {'ID': device_id},
                           'char_inode': Path(f'/dev/ublkc{device_id}').stat().st_ino,
                           'registration_inode': registration.stat().st_ino,
                           'diskseq': disk.read_text().strip() if disk.exists() else None})
        print(device)


def verify_owned(request_path, pid, device):
    directory = Path(request_path).parent
    identity_path = directory / 'identity.json'
    if not identity_path.exists():
        raise ValueError('missing process ownership receipt; retain guest resources')
    identity = json.loads(identity_path.read_text())
    if identity['pid'] != pid:
        raise ValueError('PID changed')
    assert_identity(pid, identity['binary'], identity['start_ticks'])
    receipt_path = directory / 'device.json'
    if receipt_path.exists():
        receipt = json.loads(receipt_path.read_text())
        if device != receipt['device']:
            raise ValueError('device path changed')
        registration = Path(f"/sys/class/ublk-char/ublkc{receipt['info']['ID']}")
        if registration.exists() and registration.stat().st_ino != receipt['registration_inode']:
            raise ValueError('registration replaced; refusing reap')
        char = Path(f"/dev/ublkc{receipt['info']['ID']}")
        if char.exists() and char.stat().st_ino != receipt['char_inode']:
            raise ValueError('character device replaced; refusing reap')
        disk = Path(f'/sys/class/block/{Path(device).name}/diskseq')
        if disk.exists() and disk.read_text().strip() != receipt['diskseq']:
            raise ValueError('block device replaced; refusing reap')
    elif list(Path('/sys/class/ublk-char').glob('ublkc*')):
        raise ValueError('unclaimed registration after failed startup; retain guest resources')


def cleanup_receipt(request_path, status, stuck):
    directory = Path(request_path).parent
    registrations = list(Path('/sys/class/ublk-char').glob('ublkc*'))
    passed = status == 0 and stuck == 0 and not registrations
    save(directory / 'cleanup.json', {'verified': passed, 'status': status, 'stuck': stuck,
                                      'registrations_remaining': [p.name for p in registrations],
                                      'method': 'reused perf-profile stop_server, exact owned ID only'})
    if not passed:
        raise ValueError('trial or cleanup failed; no restart')


def dry_run(plan_path, plan, cohort_id=None):
    cohorts = [c for c in plan['cohorts'] if not cohort_id or c['id'] == cohort_id]
    if not cohorts:
        raise ValueError('unknown cohort')
    print(f"DRY-RUN: {len(cohorts)} cohorts; {sum(len(c['schedule']) for c in cohorts)} rows; no device or host access")
    print('Guest execution requires final dispatch head, clean source tree, build receipt and exact marker hashes.')
    for c in cohorts[:1]:
        cmd = ['timeout', '--signal=INT', '--kill-after=45s', '1845s', 'bash', 'scripts/batch-copy-run.sh', '--guest',
               '--plan', str(plan_path), '--marker', '.scratch/disposable-guest.json', '--cohort', c['id'],
               '--results', '.scratch/batch-copy-results/' + c['id'], '--max-seconds', '1800']
        print(shlex.join(cmd))
        print('Variants: ' + json.dumps(c['variants'], sort_keys=True))
        print('Schedule: ' + ','.join(f"{e['phase']}:{e['round']}:{e['kind']}:{e['variant']}" for e in c['schedule']))


def check_guest_runtime():
    if not callable(getattr(os, 'pidfd_open', None)) or not callable(getattr(signal, 'pidfd_send_signal', None)):
        raise ValueError('guest Python pidfd APIs are missing; offline staging blocker before device creation')


def execute(args, plan):
    if platform.system() != 'Linux' or platform.machine() not in ('x86_64', 'amd64'):
        raise ValueError('guest execution requires Linux amd64; dry-run is portable')
    check_guest_runtime()
    if not args.marker or not args.cohort or not args.results or not 60 <= args.max_seconds <= 1800:
        raise ValueError('guest requires marker, exactly one cohort, new results directory and 60..1800s bound')
    verify_sources(plan)
    marker = json.loads(under(args.marker, ROOT / '.scratch').read_text())
    guest_kind = subprocess.check_output(['systemd-detect-virt', '--vm'], text=True).strip()
    marker_check(marker, plan, hostname=socket.gethostname(), kernel=platform.release(), guest_kind=guest_kind)
    if marker.get('boot_id') != Path('/proc/sys/kernel/random/boot_id').read_text().strip():
        raise ValueError('marker is from a different boot')
    if marker.get('cpu_affinity') != sorted(os.sched_getaffinity(0)):
        raise ValueError('preconfigured CPU budget changed')
    if marker.get('gomaxprocs') != 2:
        raise ValueError('marker must disclose GOMAXPROCS=2')
    if os.geteuid() != 0:
        caps = int(re.search(r'^CapEff:\s+([0-9a-f]+)', Path('/proc/self/status').read_text(), re.M)[1], 16)
        if not caps & (1 << 21):
            raise ValueError('pre-existing CAP_SYS_ADMIN required; runner never elevates')
    build_path = ROOT / '.scratch/vm-bin/batch-copy-build.json'
    if not build_path.is_file():
        raise ValueError('offline batch-copy build provenance receipt missing')
    build = json.loads(build_path.read_text())
    if build.get('head') != plan['provenance']['head'] or build.get('tree_sha256') != plan['provenance']['tree_sha256'] or build.get('binaries') != {k: v['sha256'] for k, v in plan['provenance']['binaries'].items()}:
        raise ValueError('binary build/source binding differs')
    cohort = next((c for c in plan['cohorts'] if c['id'] == args.cohort), None)
    if not cohort:
        raise ValueError('unknown cohort')
    if not platform.release().startswith(cohort['kernel_series'] + '.') and platform.release() != cohort['kernel_series']:
        raise ValueError('running kernel does not match cohort')
    for command in ('fio', 'blockdev', 'timeout', 'tail', 'awk', 'bash'):
        subprocess.run(['which', command], check=True, stdout=subprocess.DEVNULL)
    g = cohort['geometry']
    available = int(re.search(r'^MemAvailable:\s+(\d+) kB', Path('/proc/meminfo').read_text(), re.M)[1])*1024
    reservation = g['size_bytes'] + g['queues']*g['depth']*g['max_io_bytes'] + g['fio_jobs']*g['fio_depth']*g['block_bytes'] + 256*1024**2
    if available < reservation:
        raise ValueError('guest memory staging blocker: insufficient headroom for bounded geometry')
    directory = under(args.results, ROOT / '.scratch')
    if directory.exists():
        raise ValueError('results path must be new; never resume/restart partial measurements')
    directory.mkdir(parents=True)
    lock = (ROOT / '.scratch/batch-copy.lock').open('w')
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    binary = under(ROOT / plan['provenance']['binaries']['ublk-mem']['path'])
    probe = json.loads(subprocess.check_output([str(binary), '-measure-probe'], text=True, timeout=15))
    if not probe.get('known') or probe.get('devices') or list(Path('/sys/class/ublk-char').glob('ublkc*')) or list(Path('/sys/class/block').glob('ublkb*')):
        raise ValueError('known GET_FEATURES and empty ublk registration required; no module load or global reap')
    if not Path('/sys/class/ublk-char').is_dir():
        raise ValueError('ublk-char sysfs class missing')
    if marker.get('panic_on_warn') != Path('/proc/sys/kernel/panic_on_warn').read_text().strip():
        raise ValueError('kernel warning policy differs from disclosed marker')
    cli_help = {}
    for name, data in plan['provenance']['binaries'].items():
        help_result = subprocess.run([str(under(ROOT / data['path'])), '-help'], capture_output=True, text=True, timeout=10, check=True)
        help_text = help_result.stdout + help_result.stderr
        for flag in (plan['manifest']['cli_help']['required_flags'] if name != 'verify' else ('-device','-duration','-size','-seed','-direct')):
            if not re.search(r'^\s+' + re.escape(flag) + r'(?:\s|$)', help_text, re.M):
                raise ValueError(f'CLI help missing selector {flag}: {name}')
        cli_help[name] = help_text
    cgroup_snapshot(marker, os.getpid())
    manifest = {'schema': 1, 'plan_sha256': planner.digest(args.plan), 'cohort': cohort['id'],
                'provenance': plan['provenance'], 'marker': marker, 'probe': probe, 'guest_kind': guest_kind,
                'kernel_release': platform.release(), 'guest_root': str(ROOT), 'status': 'running', 'build_receipt': build,
                'fio_version': subprocess.check_output(['fio', '--version'], text=True).strip(),
                'tools': {'strace': bool(shutil.which('strace'))},
                'euid': os.geteuid(), 'cli_help': cli_help, 'started_ns': time.time_ns()}
    save(directory / 'manifest.json', manifest)
    deadline = time.monotonic() + args.max_seconds
    session_token = secrets.token_hex(32)
    child_env = dict(os.environ, BATCH_COPY_SESSION=session_token)
    rows = []
    try:
        for sequence, entry in enumerate(cohort['schedule']):
            if time.monotonic() >= deadline:
                raise TimeoutError('bounded cohort deadline reached; retain partial results')
            variant = cohort['variants'][entry['variant']]
            row = dict(entry, sequence=sequence, source_head=plan['provenance']['head'],
                       tree_sha256=plan['provenance']['tree_sha256'], kernel_release=platform.release(),
                       geometry=cohort['geometry'], variant_spec=variant, latency_type='fio_completion_clat')
            required = sum(plan['manifest']['feature_bits'][k] for k in variant['requires'])
            reason = variant.get('reason') if variant['support'] == 'unsupported' else None
            if probe['features'] & required != required:
                reason = 'required kernel capability absent in GET_FEATURES'
            if variant['copy'] == 'zero' and marker['panic_on_warn'] != '0':
                reason = 'pre-existing zero-copy UBSAN diagnostic with panic_on_warn enabled; no kernel setting changes'
            if variant['backend'] == 'brd' and (not marker.get('brd') or entry['phase'] == 'profile'):
                reason = 'brd is not pre-staged' if not marker.get('brd') else 'brd has no server syscall profile'
            if entry['phase'] == 'profile' and not manifest['tools']['strace']:
                reason = 'strace unavailable for diagnostic profile'
            if reason:
                row.update(status='unsupported', reason=reason, capability_required=required,
                           capability_actual=probe['features'])
            else:
                trial = directory / entry['id']
                trial.mkdir()
                name = 'ublk-' + variant['backend']
                selected_binary = None if name == 'ublk-brd' else str(under(ROOT / plan['provenance']['binaries'][name]['path']))
                request = {'plan': {k:plan[k] for k in ('schema','manifest','provenance','dependency')}, 'cohort': cohort, 'entry': entry, 'variant': variant,
                           'binary': selected_binary, 'deadline_monotonic': deadline, 'session_token': session_token,
                           'bundle_directory': str(directory), 'marker': marker, 'controller_pid': os.getpid()}
                request_path = trial / 'request.json'
                save(request_path, request)
                backing = None
                if variant['backend'] == 'brd':
                    brd = marker['brd']
                    if brd.get('exclusive') is not True or brd.get('purpose') != 'batch-copy-context':
                        raise ValueError('brd requires an explicit exclusive measurement lease')
                    device = brd['device']
                    if not re.fullmatch('/dev/ram[0-9]+', device) or not stat.S_ISBLK(Path(device).stat().st_mode):
                        raise ValueError('brd marker must name a pre-staged RAM block device')
                    sysfs = Path('/sys/class/block') / Path(device).name
                    if (sysfs / 'diskseq').read_text().strip() != brd['diskseq'] or Path(device).stat().st_rdev != brd['rdev']:
                        raise ValueError('brd identity changed')
                    if int(subprocess.check_output(['blockdev', '--getsize64', device], text=True)) != cohort['geometry']['size_bytes']:
                        raise ValueError('brd size differs')
                    save(trial / 'device.json', {'device': device, 'brd': brd,
                         'effective_geometry': {'queues': None, 'depth': None, 'max_io_bytes': None, 'size_bytes': cohort['geometry']['size_bytes']}})
                    worker(request_path, device, None, trial / 'device.json')
                    if (sysfs / 'diskseq').read_text().strip() != brd['diskseq']:
                        raise ValueError('brd replaced during trial')
                    save(trial / 'cleanup.json', {'verified': True, 'method': 'pre-staged brd lease ended; device remains coordinator-owned'})
                else:
                    flags = ['-size', '512M', '-queues', str(cohort['geometry']['queues']), '-depth', str(cohort['geometry']['depth']), '-measure-info', '-dispatch', 'goroutine']
                    if variant['protocol'] == 'batch':
                        flags += ['-measure-batch']
                    if variant['copy'] != 'default':
                        flags += ['-measure-copy', variant['copy']]
                    if variant['backend'] == 'mem':
                        flags += ['-backend', 'ram']
                    else:
                        # Existing guest tmpfs only; never mount or reconfigure one.
                        backing_dir = under(marker['tmpfs_directory'], ROOT / '.scratch')
                        if subprocess.check_output(['stat', '-f', '-c', '%T', str(backing_dir)], text=True).strip() != 'tmpfs':
                            raise ValueError('loop backing directory is not a pre-staged tmpfs')
                        backing = backing_dir / (entry['id'] + '.img')
                        with backing.open('xb') as file:
                            file.truncate(cohort['geometry']['size_bytes'])
                        flags += ['-file', str(backing)]
                    lifecycle = trial / 'lifecycle.sh'
                    lifecycle.write_text(lifecycle_script())
                    # The shell is the server's parent and reuses stop_server's actual wait/reap.
                    launch = subprocess.Popen(['bash', str(lifecycle), selected_binary, str(request_path), str(trial / 'server.log'), str(backing or ''), *flags],
                                              env=child_env, start_new_session=True)
                    try:
                        code = launch.wait(timeout=max(1, deadline - time.monotonic()) + 75)
                    except (BaseException,):
                        if launch.poll() is None:
                            os.killpg(launch.pid, signal.SIGINT)
                            try:
                                launch.wait(timeout=75)
                            except subprocess.TimeoutExpired:
                                raise ValueError('owned lifecycle stuck; preserve resources and discard guest')
                        raise
                    if code != 0:
                        raise ValueError(f'owned trial failed ({code}); timed evidence retained, no restart')
                    if backing:
                        backing.unlink()
                measurement = json.loads((trial / 'measurement.json').read_text())
                cleanup = json.loads((trial / 'cleanup.json').read_text())
                row.update(status='complete', **measurement, cleanup=cleanup,
                           binary_sha256=None if not selected_binary else planner.digest(selected_binary),
                           raw={p.name: {'path': str(p.relative_to(directory)), 'sha256': planner.digest(p)}
                                for p in trial.iterdir() if p.is_file() and p.name in ('timed.fio.json', 'cpu.json', 'precondition.fio.json', 'postcondition.fio.json', 'cleanup.json', 'device.json', 'syscalls.txt', 'before.oracle.log', 'after.oracle.log')})
            rows.append(row)
            save(directory / 'rows.json', rows)
        manifest.update(status='complete', ended_ns=time.time_ns())
    except BaseException as exc:
        if 'row' in locals() and (not rows or rows[-1]['id'] != row['id']):
            row.update(status='failed', error=str(exc))
            rows.append(row)
            save(directory / 'rows.json', rows)
        manifest.update(status='failed', error=str(exc), ended_ns=time.time_ns())
        raise
    finally:
        save(directory / 'manifest.json', manifest)
        lock.close()
    print(f'Completed {len(rows)} explicit trial rows: {directory}')


def main():
    # Internal lifecycle operations accept only clone-local requests and owned IDs.
    if len(sys.argv) > 1 and sys.argv[1] in ('--trial-worker', '--await-owned', '--verify-owned', '--cleanup-receipt', '--cleanup-device', '--signal-owned', '--verify-reap'):
        operation, request, *values = sys.argv[1:]
        under(request, ROOT / '.scratch')
        data = json.loads(Path(request).read_text())
        if platform.system() != 'Linux' or not os.environ.get('BATCH_COPY_SESSION') or data.get('session_token') != os.environ['BATCH_COPY_SESSION']:
            raise ValueError('internal lifecycle requires an authorized disposable-guest session')
        bundle = under(data['bundle_directory'], ROOT / '.scratch')
        manifest = json.loads((bundle / 'manifest.json').read_text())
        marker_check(manifest['marker'], data['plan'], hostname=socket.gethostname(),
                     kernel=platform.release(), guest_kind=manifest['guest_kind'])
        if manifest['status'] != 'running':
            raise ValueError('lifecycle session is no longer running')
        if operation == '--trial-worker':
            worker(request, values[0], values[1], values[2])
        elif operation == '--await-owned':
            await_owned(request, int(values[0]), values[1])
        elif operation == '--verify-reap':
            identity = json.loads((Path(request).parent / 'identity.json').read_text())
            receipt = json.loads((Path(request).parent / 'device.json').read_text())
            if str(receipt['info']['ID']) != values[0]:
                raise ValueError('refusing unrelated device ID')
            verify_owned(request, identity['pid'], receipt['device'])
        elif operation == '--signal-owned':
            if not signal_owned(request, int(values[0]), values[1]):
                sys.exit(1)
        elif operation == '--cleanup-device':
            recover_cleanup_device(request, int(values[0]))
        elif operation == '--verify-owned':
            verify_owned(request, int(values[0]), values[1])
        else:
            cleanup_receipt(request, int(values[0]), int(values[1]))
        return
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument('--dry-run', action='store_true')
    mode.add_argument('--guest', action='store_true')
    parser.add_argument('--plan', required=True)
    parser.add_argument('--marker')
    parser.add_argument('--cohort')
    parser.add_argument('--results')
    parser.add_argument('--max-seconds', type=int, default=1800)
    args = parser.parse_args()
    plan = read_plan(args.plan)
    if args.dry_run:
        dry_run(args.plan, plan, args.cohort)
    else:
        execute(args, plan)


if __name__ == '__main__':
    try:
        main()
    except (ValueError, OSError, KeyError, subprocess.SubprocessError, TimeoutError) as exc:
        print(f'batch-copy: {exc}', file=sys.stderr)
        sys.exit(2)
