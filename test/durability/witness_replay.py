#!/usr/bin/env python3
"""Read-only replay of bounded synthetic regular-file durability witnesses."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import stat

BLOCK = 512
MAX_BYTES = 1024 * 1024
MAX_EVENTS = 4096


class Rejected(ValueError):
    """A stable reason code followed by diagnostic context."""


def require(condition, reason):
    if not condition:
        raise Rejected(reason)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def regular_bytes(path, cap):
    # O_NONBLOCK prevents FIFO opens from hanging; fstat precedes every read.
    require(stat.S_ISREG(os.lstat(path).st_mode), 'REGULAR_FILE_REQUIRED')
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    try:
        info = os.fstat(fd)
        require(stat.S_ISREG(info.st_mode), 'REGULAR_FILE_REQUIRED')
        require(info.st_size <= cap, 'SIZE_LIMIT')
        with os.fdopen(fd, 'rb', closefd=False) as stream:
            data = stream.read(cap + 1)
            require(len(data) <= cap, 'SIZE_LIMIT')
            return data
    finally:
        os.close(fd)


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, 'DUPLICATE_JSON_KEY')
        result[key] = value
    return result


def keys(value, expected):
    require(isinstance(value, dict) and set(value) == set(expected.split()),
            'SCHEMA_FIELDS')


def integer(value, lower, upper):
    return type(value) is int and lower <= value <= upper


def replay(witness, guest_root, binary, source_sha, candidate_sha):
    witness, guest_root = Path(witness).resolve(), Path(guest_root).resolve()
    require(not witness.is_relative_to(guest_root), 'WITNESS_NOT_EXTERNAL')
    try:
        packet = json.loads(regular_bytes(witness, 4 * MAX_BYTES),
                            object_pairs_hook=unique_object)
    except (json.JSONDecodeError, UnicodeDecodeError) as exc:
        raise Rejected('INCOMPLETE_WITNESS') from exc
    keys(packet, 'version synthetic qualification claims source_sha candidate_sha binary_sha256 size events complete')
    require(type(packet['version']) is int and packet['version'] == 1 and packet['synthetic'] is True and
            packet['qualification'] == 'unqualified', 'QUALIFICATION_CLAIM')
    keys(packet['claims'], 'daemon_crash guest_reset physical_host_cache_loss')
    require(all(value is False for value in packet['claims'].values()), 'LIVE_CLAIM')
    for name, length in [('source_sha', 40), ('candidate_sha', 40), ('binary_sha256', 64)]:
        require(isinstance(packet[name], str) and
                re.fullmatch('[0-9a-f]{%d}' % length, packet[name]), 'HASH_FORMAT')
    require(packet['source_sha'] == source_sha, 'SOURCE_SHA_MISMATCH')
    require(packet['candidate_sha'] == candidate_sha, 'CANDIDATE_SHA_MISMATCH')
    require(packet['binary_sha256'] == digest(regular_bytes(binary, 64 * MAX_BYTES)),
            'BINARY_HASH_MISMATCH')
    size = packet['size']
    require(integer(size, BLOCK, MAX_BYTES) and size % BLOCK == 0, 'SIZE_LIMIT')
    require(packet['complete'] is True, 'INCOMPLETE_WITNESS')
    events = packet['events']
    require(isinstance(events, list) and 1 <= len(events) <= MAX_EVENTS, 'EVENT_LIMIT')
    durable = [bytes(BLOCK) for _ in range(size // BLOCK)]
    possible = [{b} for b in durable]
    pending, acked, used = {}, {}, set()
    epoch, phase, recovered = 0, 'running', 0
    for seq, event in enumerate(events, 1):
        require(isinstance(event, dict), 'SCHEMA_FIELDS')
        require(type(event.get('seq')) is int and event['seq'] == seq, 'SEQUENCE_ORDER')
        require(type(event.get('epoch')) is int and event['epoch'] == epoch, 'EPOCH_ORDER')
        kind = event.get('kind')
        if kind == 'submit':
            keys(event, 'seq epoch kind id op offset length data_hex data_sha256')
            require(phase == 'running', 'EVENT_PHASE')
            require(not any(p['op'] == 'FLUSH' for p in pending.values()), 'UNORDERED_FLUSH')
            ident, op = event['id'], event['op']
            require(isinstance(ident, str) and 1 <= len(ident) <= 64, 'OPERATION_ID')
            require(ident not in used, 'DUPLICATE_OPERATION')
            require(op in ('WRITE', 'FUA', 'FLUSH'), 'OPERATION_KIND')
            offset, length = event['offset'], event['length']
            if op == 'FLUSH':
                require(type(offset) is int and offset == 0 and type(length) is int and
                        length == 0 and event['data_hex'] == '' and
                        event['data_sha256'] == digest(b''), 'FLUSH_FIELDS')
                # The contract is deliberately serial: a barrier cannot race an
                # outstanding write. Multi-queue ordering needs live evidence.
                require(not pending, 'UNORDERED_FLUSH')
            else:
                require(integer(offset, 0, size - BLOCK) and offset % BLOCK == 0 and
                        type(length) is int and length == BLOCK, 'WRITE_RANGE')
                require(not any(p['op'] != 'FLUSH' and p['offset'] == offset
                                for p in pending.values()), 'OVERLAPPING_PENDING_WRITE')
                try:
                    require(isinstance(event['data_hex'], str) and
                            re.fullmatch('[0-9a-fA-F]{1024}', event['data_hex']), 'DATA_ENCODING')
                    data = bytes.fromhex(event['data_hex'])
                except ValueError as exc:
                    raise Rejected('DATA_ENCODING') from exc
                require(len(data) == BLOCK and digest(data) == event['data_sha256'], 'DATA_DIGEST')
                possible[offset // BLOCK].add(data)
            used.add(ident)
            pending[ident] = event
        elif kind == 'ack':
            keys(event, 'seq epoch kind id')
            require(phase == 'running' and isinstance(event['id'], str) and
                    event['id'] in pending, 'ACK_WITHOUT_SUBMIT')
            operation = pending.pop(event['id'])
            if operation['op'] == 'FLUSH':
                for block, data in acked.items():
                    durable[block] = data
                    possible[block] = {data}
            else:
                block = operation['offset'] // BLOCK
                data = bytes.fromhex(operation['data_hex'])
                acked[block] = data
                if operation['op'] == 'FUA':
                    durable[block] = data
                    possible[block] = {data}
        elif kind == 'crash':
            keys(event, 'seq epoch kind model')
            require(phase == 'running' and event['model'] == 'synthetic', 'EVENT_PHASE')
            phase = 'crashed'
        elif kind == 'recover':
            keys(event, 'seq epoch kind image observations')
            require(phase == 'crashed', 'EVENT_PHASE')
            relative = event['image']
            require(isinstance(relative, str) and relative and not Path(relative).is_absolute() and
                    '..' not in Path(relative).parts, 'IMAGE_PATH')
            image = guest_root / relative
            require(image.resolve().is_relative_to(guest_root), 'IMAGE_PATH')
            # Reject symlinks in every component before opening the image.
            require(not any(p.is_symlink() for p in [image, *image.parents]
                            if p.is_relative_to(guest_root)), 'IMAGE_PATH')
            data = regular_bytes(image, MAX_BYTES)
            require(len(data) == size, 'RECOVERY_SIZE')
            observations = event['observations']
            require(isinstance(observations, list) and len(observations) == len(durable),
                    'INCOMPLETE_OBSERVATIONS')
            for block, observation in enumerate(observations):
                keys(observation, 'offset length data_sha256')
                require(type(observation['offset']) is int and observation['offset'] == block * BLOCK and
                        type(observation['length']) is int and observation['length'] == BLOCK, 'OBSERVATION_RANGE')
                actual = data[block * BLOCK:(block + 1) * BLOCK]
                require(observation['data_sha256'] == digest(actual), 'OBSERVATION_DIGEST')
                require(actual in possible[block], 'RECOVERY_DATA_MISMATCH')
                durable[block] = actual
            possible = [{b} for b in durable]
            pending, acked = {}, {}
            epoch += 1
            recovered += 1
            phase = 'running'
        else:
            raise Rejected('EVENT_KIND')
    require(recovered > 0 and events[-1]['kind'] == 'recover', 'INCOMPLETE_WITNESS')
    return dict(replay='PASS', synthetic=True, qualification='unqualified',
                claims=packet['claims'], epochs=recovered)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ('witness', 'guest-root', 'binary', 'source-sha', 'candidate-sha'):
        parser.add_argument('--' + name, required=True)
    args = parser.parse_args()
    try:
        result = replay(args.witness, args.guest_root, args.binary,
                        args.source_sha, args.candidate_sha)
    except (Rejected, OSError) as exc:
        print(json.dumps(dict(replay='REJECT', reason=str(exc), qualification='unqualified')))
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
