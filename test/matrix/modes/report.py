#!/usr/bin/env python3
"""Validate and summarize raw ublk-modes serial JSON, without running a device."""
import argparse
import gzip
import hashlib
import json
import math
from pathlib import Path
import re
import statistics

SIZE = 256 << 20
MODERN = ['copy', 'user-copy', 'batch', 'zero-copy-auto', 'batch-zero-copy-auto', 'shared-memory']
LEGACY = ['copy', 'zero-copy-auto']
REQUIRED = {'copy': 0, 'user-copy': 1 << 7, 'batch': 1 << 15,
            'zero-copy-auto': (1 << 0) | (1 << 11),
            'batch-zero-copy-auto': (1 << 0) | (1 << 11) | (1 << 15),
            'shared-memory': 1 << 19}


def require(ok, message):
    if not ok:
        raise ValueError(message)


def prefix(counts, name):
    return sum(v for k, v in counts.items() if k.startswith(name))


def paired(samples, blocks):
    """Geometric mean of each ABBA block's B/A; return the block spread too."""
    ratios = []
    for block in range(blocks):
        group = [s for s in samples if s['block'] == block]
        require([(s['position'], s['arm']) for s in group] == list(enumerate('ABBA')),
                f'block {block}: expected complete ordered ABBA')
        a = statistics.mean(s['iops'] for s in group if s['arm'] == 'A')
        b = statistics.mean(s['iops'] for s in group if s['arm'] == 'B')
        require(min(a, b) > 0, 'empty throughput sample')
        ratios.append(b / a)
    return math.exp(statistics.mean(math.log(x) for x in ratios)), ratios


def validate(records):
    by_kind = {}
    for r in records:
        if 'kind' in r:
            by_kind.setdefault(r['kind'], []).append(r['data'])
    require(by_kind.get('finished') == [{'ok': True}], 'guest did not finish successfully')
    require(len(by_kind.get('meta', [])) == 1, 'missing or duplicate metadata')
    meta = by_kind['meta'][0]
    require(not meta['proof_only'] and meta['seconds'] >= 3 and meta['blocks'] >= 2,
            'full experiment needs at least two ABBA blocks and three seconds per sample')
    require(meta['size'] == SIZE and meta['queues'] == 1 and meta['depth'] == 64, 'unexpected geometry')
    modes = MODERN if meta['kernel'].startswith('7.') else LEGACY
    require(meta['kernel'].startswith(('7.', '6.16.')), 'wrong kernel series')
    require(len(by_kind.get('kernel-log', [])) == 1, 'missing kernel log')
    log = by_kind['kernel-log'][0]
    require(not log['warnings'], 'guest reported a kernel warning')
    require(not re.search(r'WARNING:|BUG:|Oops:|Kernel panic|UBSAN:|KASAN:|general protection fault|INFO: task .*blocked for more than', log['dmesg']),
            'kernel log contains an unreported warning')
    functions = by_kind.get('trace-filter', [[]])[0]
    require(any(f.startswith('ublk_copy_user_pages') for f in functions), 'copy function was not instrumented')
    require('io_read_fixed' in functions and 'io_write_fixed' in functions,
            'fixed I/O functions were not instrumented')
    manual_trace = any(f.startswith('ublk_register_io_buf') for f in functions)
    if not manual_trace:
        require(meta['kernel'].startswith('6.16.') and 'ublk_ch_uring_cmd' in functions and 'ublk_start_io' in functions,
                'neither manual-registration nor per-command instrumentation is available')
    devices = by_kind.get('device', [])
    require(len(devices) == 2 * len(modes), 'missing device readback')
    labels = {d['label']: d for d in devices}
    require(len(labels) == len(devices), 'duplicate device label')
    for mode in modes:
        require(mode in labels and mode+'-control' in labels, 'missing mode/control device pair')
        require(labels[mode]['mode'] == mode and labels[mode+'-control']['mode'] == 'copy', 'wrong comparison arm')
    for d in devices:
        bits = REQUIRED[d['mode']]
        require(d['kernel_info']['Features'] & bits == bits, 'kernel cleared requested feature')
        require(int(meta['probe']['features'], 16) & bits == bits, 'GET_FEATURES disagrees with device readback')
        if d['mode'] == 'copy':
            require(d['kernel_info']['Features'] & ((1 << 0) | (1 << 7) | (1 << 11) | (1 << 15) | (1 << 19)) == 0, 'copy control has an advanced mode enabled')
        require(d['nomerges'] == '2', 'merge setting differs between arms')
    proofs = by_kind.get('proof', [])
    require([p['mode'] for p in proofs] == modes, 'missing or reordered mode proof')
    for p in proofs:
        mode, c, b = p['mode'], p['kernel_functions'], p['backend']
        require(p['verify_ok'] and p['verify_bytes'] == SIZE, 'verification failed')
        require(min(c.values(), default=0) >= 0, 'function counter went backwards')
        copies = prefix(c, 'ublk_copy_user_pages')
        if 'zero-copy' in mode:
            require(copies == b['backend_reads'] == b['backend_writes'] == 0, 'zero-copy copied bytes')
            require(c.get('io_read_fixed', 0) > 0 and c.get('io_write_fixed', 0) > 0, 'no fixed-buffer I/O')
            if manual_trace:
                require(prefix(c, 'ublk_register_io_buf') == 0, 'automatic registration fell back to manual')
            else:
                # 6.16 inlines the registration helper into the command dispatcher.
                # Each data request needs one COMMIT_AND_FETCH; manual registration
                # and unregistration would add two more dispatcher invocations.
                require(c.get('ublk_ch_uring_cmd', 0) == c.get('ublk_start_io', 0) == 4096,
                        '6.16 automatic registration has extra or missing data commands')
        elif mode == 'shared-memory':
            require(copies == b['shared_fallback'] == 0 and b['shared_alias'] > 0, 'shared memory fell back to copying')
        else:
            require(copies > 0 and b['backend_reads'] > 0 and b['backend_writes'] > 0, 'inactive copy control')
    fio = by_kind.get('fio', [])
    expected = len(modes) * (1 + 8 * meta['blocks'])
    require(len(fio) == expected, f'expected {expected} fio records, got {len(fio)}')
    samples = {mode: {w: [] for w in ['randread', 'read']} for mode in modes}
    labels = set()
    for f in fio:
        label = f['label']
        require(label not in labels, 'duplicate sample label')
        labels.add(label)
        require(f['ok'], f'failed fio: {label}')
        jobs = f['result']['jobs']
        require(len(jobs) == 1 and jobs[0]['error'] == 0, 'fio reported an error')
        j = jobs[0]
        command = f['command']
        require(all(v in command for v in ['--direct=1', '--iodepth=32', '--ioengine=io_uring', '--numjobs=1', '--size=256m']),
                'wrong fio geometry')
        require(all(j[d]['short_ios'] == j[d]['drop_ios'] == 0 for d in ['read', 'write']), 'short or dropped I/O')
        if label.startswith('verify-'):
            require(label[7:] in modes, 'unknown verified mode')
            require('--verify=crc32c' in command and '--do_verify=1' in command and '--verify_fatal=1' in command, 'not CRC32C verification')
            require(j['read']['io_bytes'] == j['write']['io_bytes'] == SIZE, 'incomplete 256 MiB verification')
        else:
            m = re.fullmatch(r'(.+)-(randread|read)-(\d+)-(\d+)-([AB])', label)
            require(m is not None, f'unrecognized sample: {label}')
            mode, work, block, pos, arm = m.groups()
            require(mode in modes and int(block) < meta['blocks'], 'unexpected sample')
            bs = '4k' if work == 'randread' else '1m'
            require('--bs='+bs in command and '--rw='+work in command and '--runtime='+str(meta['seconds']) in command and '--ramp_time=1' in command, 'wrong workload')
            require(j['read']['runtime'] >= meta['seconds'] * 1000, 'short measurement')
            require(j['read']['total_ios'] > 0 and j['read']['iops'] > 0, 'empty measurement')
            if 'zero-copy' in mode and arm == 'B':
                require(f['backend']['backend_reads'] == f['backend']['backend_writes'] == 0, 'timed zero-copy used the backend copy path')
            if mode == 'shared-memory' and arm == 'B':
                require('--mem=mmapshared:/run/shared-memory.iomem' in command, 'fio did not map registered memory')
                require(f['backend']['shared_alias'] > 0 and f['backend']['shared_fallback'] == 0, 'timed shared-memory fallback')
            samples[mode][work].append(dict(block=int(block), position=int(pos), arm=arm,
                iops=j['read']['iops'], mb_s=j['read']['bw_bytes']/1e6))
    rows = []
    for mode in modes:
        for work in ['randread', 'read']:
            group = samples[mode][work]
            ratio, ratios = paired(group, meta['blocks'])
            _, floor_ratios = paired(samples['copy'][work], meta['blocks'])
            floor = max(max(x, 1/x)-1 for x in floor_ratios)
            rows.append(dict(mode=mode, workload=work, iops=statistics.mean(s['iops'] for s in group if s['arm']=='B'),
                mb_s=statistics.mean(s['mb_s'] for s in group if s['arm']=='B'),
                copy_iops=statistics.mean(s['iops'] for s in group if s['arm']=='A'),
                copy_mb_s=statistics.mean(s['mb_s'] for s in group if s['arm']=='A'), ratio=ratio,
                block_ratios=ratios, floor=floor, verify='CRC32C 256 MiB pass'))
    return dict(meta=meta, rows=rows, proofs=proofs)


def read_run(path):
    opener = gzip.open if path.suffix == '.gz' else open
    with opener(path, 'rt') as f:
        records = [json.loads(line) for line in f if line.strip()]
    result = validate(records)
    result['raw_file'] = path.parent.name+'/'+path.name
    # Hash the uncompressed serial stream so compressed copies bind identically.
    with opener(path, 'rb') as f:
        result['serial_sha256'] = hashlib.sha256(f.read()).hexdigest()
    return result


def markdown(runs):
    lines = ['# Advanced mode measurements', '',
        'Measured in disposable x86_64 KVM guests, two vCPUs and 2 GiB RAM, with fio 3.39,',
        'a 256 MiB tmpfs file, one queue, depth 64 and 1 MiB maximum I/O. Each timed fio',
        'job uses O_DIRECT, QD32, one job and a one-second ramp.',
        'Ordered ABBA blocks compare each mode with a separate copy-mode device',
        'over the same backing file. The copy row is the independent A/A control.',
        'Ratios are geometric means of the per-block B/A mean-throughput ratios.',
        'The floor is the largest symmetric deviation from one across the A/A blocks.',
        'It is an observed noise floor, not a confidence bound. Raw samples retain',
        'commands, fio JSON, kernel feature readback, function profiles and backend counters.', '']
    for run in runs:
        meta = run['meta']
        lines.append(f"Kernel {meta['kernel']}: {meta['seconds']} measured seconds per sample and "
                     f"{meta['blocks']} ordered ABBA blocks per mode/workload.")
    lines += ['',
        'Host contention and short samples limit interpretation: these are observations',
        'of this guest, not portable throughput claims. The interval column is the range',
        'of the block ratios, not a statistical confidence interval. File I/O and',
        'the Go handler cost still apply to shared memory: it skips the ublk/kernel',
        'transfer copy, but the file backend still reads/writes the tmpfs file.', '',
        '| Mode | Kernel | Workload | IOPS or MB/s | Paired copy | Ratio to copy | Block ratio range | A/A floor | Verify |',
        '| --- | --- | --- | --- | --- | --- | --- | --- | --- |']
    for run in runs:
        for r in run['rows']:
            value = f"{r['iops']:.0f} IOPS" if r['workload']=='randread' else f"{r['mb_s']:.1f} MB/s"
            control = f"{r['copy_iops']:.0f} IOPS" if r['workload']=='randread' else f"{r['copy_mb_s']:.1f} MB/s"
            interval = f"{min(r['block_ratios']):.3f}–{max(r['block_ratios']):.3f}"
            lines.append(f"| {r['mode']} | {run['meta']['kernel']} | {'4 KiB randread' if r['workload']=='randread' else '1 MiB read'} | {value} | {control} | {r['ratio']:.3f} | {interval} | {r['floor']:.1%} | {r['verify']} |")
    lines += ['', '## Path evidence and limits', '']
    for run in runs:
        rows = {(r['mode'], r['workload']): r for r in run['rows']}
        lines.append(f"Kernel {run['meta']['kernel']}: A/A floors reached "
                     f"{rows['copy', 'randread']['floor']:.1%} for random reads and "
                     f"{rows['copy', 'read']['floor']:.1%} for sequential reads.")
        for mode in dict.fromkeys(r['mode'] for r in run['rows'] if 'zero-copy' in r['mode']):
            random = rows[mode, 'randread']['block_ratios']
            sequential = rows[mode, 'read']['block_ratios']
            lines.append(f"{mode} block ratios ranged from {min(random):.3f} to {max(random):.3f} "
                         f"for random reads and {min(sequential):.3f} to {max(sequential):.3f} "
                         'for sequential reads.')
        lines.append('')
    lines += [
        'These runs establish data-path execution and measured observations; they do',
        'not establish a reliable performance win. A quiet-host repeat is needed before',
        'using these ratios to choose a mode or make performance claims.', '',
        'Automatic registration is selected by go-ublk whenever GET_FEATURES offers it;',
        'the public API has no switch for forcing manual registration. Thus zero-copy-auto',
        'proves both fixed-buffer file I/O and automatic registration, on 6.16 and 7.3.1.',
        'The kernel readback includes SUPPORT_ZERO_COPY and AUTO_BUF_REG. During each',
        'full CRC32C write/read verification, io_read_fixed/io_write_fixed counters are',
        'positive, ublk_copy_user_pages and backend ReadAt/WriteAt counters are zero.',
        'On 7.3.1 the instrumented manual ublk_register_io_buf count is also zero.',
        'On 6.16 the compiler inlines that helper, so a missing symbol is not treated',
        'as a zero count: 4,096 ublk_ch_uring_cmd calls match 4,096 ublk_start_io calls.',
        'Each request needs its COMMIT_AND_FETCH; manual registration/unregistration',
        'would add dispatcher calls (v6.16 drivers/block/ublk_drv.c). This is the',
        'command-count proof of automatic registration on 6.16. The copy controls record',
        'positive kernel copy counts, so absence is checked against a working instrument.', '',
        'Shared memory uses fio --mem=mmapshared against an existing 40 MiB tmpfs file',
        'mapped and registered by the server. Each request must carry FlagSharedMemory',
        'and its Data slice must alias the registered region. Verification and every timed',
        'B sample require positive alias counts and zero fallback counts. Function profiling',
        'is enabled only for verification and disabled for timed measurements.', '',
        'The first diagnostic run with default merging verified all bytes but recorded',
        '145 shared-memory fallbacks among 3,233 requests. The kernel requires each whole',
        'request to occupy one contiguous registered interval; merging can concatenate',
        'nonadjacent fio buffer slots. The measured experiment sets queue/nomerges=2',
        'and records its readback for **both arms in every mode**. This is a workload',
        'constraint, not a fix or a claim that arbitrary fio buffers become zero-copy.', '',
        'No data mismatch, kernel WARN/BUG/oops, or go-ublk correctness bug was observed',
        'in these completed runs. The earlier missing-measurement status is superseded',
        'only for the kernels, geometry and modes listed here. Cold storage, manual',
        'registration, larger queue counts and long-run stability remain unmeasured.', '',
        '## Reproduction and raw capture binding', '',
        'Build with test/matrix/build-modes.sh and boot with test/matrix/run-modes.py',
        '(--matrix-home, --kernel, --out and --qemu). The host runner refuses root and',
        'the exact hostname forge; only the disposable guest loads ublk_drv. Supply',
        'userland.cpio and extracted kernel packages using the standard matrix tools.',
        'Use modes/report.py with --run for each serial capture to validate and recompute',
        'this table. Companion captures are retained outside the source checkout:', '']
    for run in runs:
        lines.append(f"- `{run['raw_file']}`: uncompressed serial SHA256 `{run['serial_sha256']}`.")
    return '\n'.join(lines)+'\n'


def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--run', type=Path, action='append', required=True)
    p.add_argument('--out', type=Path)
    p.add_argument('--markdown', type=Path)
    a=p.parse_args()
    runs=[read_run(f) for f in a.run]
    require(any(r['meta']['kernel'].startswith('7.') for r in runs) and any(r['meta']['kernel'].startswith('6.16.') for r in runs), 'both kernel series are required')
    if a.out:
        a.out.write_text(json.dumps(runs, indent=2)+'\n')
    if a.markdown:
        a.markdown.write_text(markdown(runs))
    print(json.dumps({'validated_kernels':[r['meta']['kernel'] for r in runs], 'rows':sum(len(r['rows']) for r in runs)}))


if __name__=='__main__':
    main()
