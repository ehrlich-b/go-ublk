"""Explicitly synthetic file-evidence data for format controls; never measurements."""
import json

SCHEMA = 'pm-go-ublk-file-durability/v1'


def file_payload(packet, identities):
    def artifact(name, value):
        import qualification_gaps as gaps
        path = packet / 'file-results' / (name + '.json')
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(value, sort_keys=True) + '\n')
        return {'path': path.relative_to(packet).as_posix(), 'sha256': gaps.digest(path)}

    def exercise(name, **measurements):
        evidence = artifact(name, {'schema': SCHEMA, 'identities': identities,
                                   'exercise': name, 'measurements': measurements})
        return {'status': 'completed', 'measurements': measurements, 'evidence': evidence}

    payload = {'schema': SCHEMA}
    payload['mounted_io'] = exercise('mounted_io', filesystem='synthetic-ext4', mounted=True,
                                     verified_operations=50, concurrency=2, duration_seconds=60,
                                     io_errors=0, mismatches=0)
    payload['modes'] = {name: exercise(name, verified_operations=10, mismatches=0,
                                     **({'writes_rejected': 10} if name == 'read_only' else {}))
                        for name in ['sparse', 'discard', 'write_zeroes', 'read_only', 'copy', 'zero_copy']}
    payload['flush_fua'] = exercise('flush_fua', flush_acknowledged=10, flush_verified=10,
                                   fua_acknowledged=10, fua_verified=10, lost_acknowledged=0,
                                   flush_semantics='acknowledged-data-survives-tested-events',
                                   fua_semantics='acknowledged-data-survives-tested-events')
    witness = {
        'schema': SCHEMA, 'identities': identities, 'location': 'outside-guest-and-daemon',
        'flush_acknowledged': 10, 'fua_acknowledged': 10, 'wrong_offset_exit': 1, 'lost_flush_exit': 1}
    payload['events'] = {name: exercise(name, cycles=1, verified_operations=10,
                                        lost_acknowledged=0, io_errors=0, flush_acknowledged=1,
                                        flush_verified=1, fua_acknowledged=1, fua_verified=1)
                         for name in ['daemon_crash', 'recovery', 'upgrade', 'guest_reset']}
    witness['event_evidence_sha256'] = {name: value['evidence']['sha256']
                                       for name, value in payload['events'].items()}
    payload['external_witness'] = artifact('witness', witness)
    payload['physical_cache_loss'] = {'status': 'untested', 'reason': 'Synthetic format control only.'}
    payload['teardown'] = exercise('teardown', systemd_ordering='mount stops before daemon',
                                   pending_io=2, stop_elapsed_ms=100, stop_deadline_ms=1000,
                                   teardown_elapsed_ms=100, teardown_deadline_ms=1000,
                                   fsck_exit=0, fd_before=5, fd_after=5, processes_before=1,
                                   processes_after=0, devices_before=1, devices_after=0)
    payload['serial_log'] = artifact('serial', 'SYNTHETIC SERIAL LOG ONLY; NO GUEST WAS RUN')
    payload['soak'] = exercise('soak', duration_seconds=14400, verified_operations=100,
                               crash_cycles=1, upgrade_cycles=1, io_errors=0, mismatches=0)
    import qualification_gaps as gaps
    history = packet / 'context/site/content/guide/kernel-bugs.md'
    payload['original_failure_history'] = {'path': history.relative_to(packet).as_posix(),
                                           'sha256': gaps.digest(history)}
    payload['independent_oracle'] = artifact('oracle', {'schema': SCHEMA, 'identities': identities,
                                                      'verified_operations': 100, 'mismatches': 0})
    payload['supported_persistence'] = {
        'text': 'SYNTHETIC FORMAT ONLY: acknowledged FLUSH/FUA data survives the listed tested events; physical cache loss is untested.',
        'scope': ['daemon_crash', 'recovery', 'upgrade', 'guest_reset'], 'power_loss_guarantee': False}
    return payload
