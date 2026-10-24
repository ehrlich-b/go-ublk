"""Independent seeded packets and byte images, never a live durability claim."""
import copy
import hashlib
import json
import os
from pathlib import Path
import random
import subprocess
import tempfile
import unittest

import witness_replay as replay


SOURCE = 'efc7fb9ea527e5e76bb9c6567e2bfa8b2ac696ab'
CANDIDATE = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
BINARY = os.environ.get('WITNESS_BINARY')


def sha(data):
    return hashlib.sha256(data).hexdigest()


class WitnessReplayTests(unittest.TestCase):
    def fixture(self, seed):
        parent = Path(os.environ.get('WITNESS_EVIDENCE_ROOT', tempfile.gettempdir()))
        parent.mkdir(parents=True, exist_ok=True)
        root = Path(tempfile.mkdtemp(prefix=f'witness-{seed}-', dir=parent))
        guest = root / 'guest'
        guest.mkdir()
        binary = Path(BINARY) if BINARY else root / 'synthetic-binary'
        if not BINARY:
            binary.write_bytes(b'synthetic executable identity only\n')
        rng = random.Random(seed)
        a, b, c, d, e = [rng.randbytes(512) for _ in range(5)]
        packet = dict(version=1, synthetic=True, qualification='unqualified',
                      claims=dict(daemon_crash=False, guest_reset=False,
                                  physical_host_cache_loss=False),
                      source_sha=SOURCE, candidate_sha=CANDIDATE,
                      binary_sha256=sha(binary.read_bytes()), size=2048,
                      events=[], complete=True)
        events = packet['events']

        def add(epoch, kind, **fields):
            events.append(dict(seq=len(events) + 1, epoch=epoch, kind=kind, **fields))

        def write(epoch, ident, op, offset, data):
            add(epoch, 'submit', id=ident, op=op, offset=offset,
                length=len(data), data_hex=data.hex(), data_sha256=sha(data))

        def recover(epoch, data):
            image = f'recovery-{epoch}.img'
            (guest / image).write_bytes(data)
            add(epoch, 'recover', image=image, observations=[
                dict(offset=i, length=512, data_sha256=sha(data[i:i+512]))
                for i in range(0, len(data), 512)])

        write(0, 'a', 'WRITE', 0, a)
        add(0, 'ack', id='a')
        write(0, 'flush', 'FLUSH', 0, b'')
        add(0, 'ack', id='flush')
        write(0, 'b', 'FUA', 512, b)
        add(0, 'ack', id='b')
        write(0, 'c', 'WRITE', 1024, c)
        add(0, 'ack', id='c')  # buffered acknowledgement is not durability
        write(0, 'd', 'FUA', 1536, d)  # submitted, never acknowledged
        add(0, 'crash', model='synthetic')
        recover(0, a + b + bytes(1024))
        write(1, 'e', 'FUA', 0, e)
        add(1, 'ack', id='e')
        add(1, 'crash', model='synthetic')
        recover(1, e + b + bytes(1024))
        witness = root / 'external-witness.json'
        witness.write_text(json.dumps(packet, indent=2) + '\n')
        (root / 'seed.json').write_text(json.dumps(dict(seed=seed, candidate=CANDIDATE))+'\n')
        return dict(root=root, guest=guest, binary=binary, witness=witness,
                    packet=packet, blocks=[a, b, c, d, e])

    def run_packet(self, f, reason=None, raw=None):
        f['witness'].write_text(raw if raw is not None else json.dumps(f['packet'], indent=2)+'\n')
        try:
            result = replay.replay(f['witness'], f['guest'], f['binary'], SOURCE, CANDIDATE)
        except replay.Rejected as exc:
            (f['root'] / 'result.json').write_text(json.dumps(dict(reason=str(exc), expected=reason))+'\n')
            if reason is None:
                raise
            self.assertEqual(str(exc), reason)
        else:
            (f['root'] / 'result.json').write_text(json.dumps(result)+'\n')
            self.assertIsNone(reason, f'accepted negative control: {reason}')
            self.assertEqual(result['qualification'], 'unqualified')
            self.assertTrue(result['synthetic'])
            self.assertFalse(any(result['claims'].values()))
        print(f'evidence={f["root"]}', flush=True)

    def update_observations(self, f, epoch):
        event = next(e for e in f['packet']['events'] if e['kind'] == 'recover' and e['epoch'] == epoch)
        data = (f['guest'] / event['image']).read_bytes()
        for ob in event['observations']:
            ob['data_sha256'] = sha(data[ob['offset']:ob['offset']+512])

    def renumber(self, f):
        for i, event in enumerate(f['packet']['events'], 1):
            event['seq'] = i

    def test_honest_synthetic(self):
        self.run_packet(self.fixture(1001))

    def test_wrong_offset(self):
        f = self.fixture(2001)
        p = f['guest'] / 'recovery-0.img'
        data = bytearray(p.read_bytes())
        data[:512], data[512:1024] = data[512:1024], data[:512]
        p.write_bytes(data)
        self.update_observations(f, 0)
        self.run_packet(f, 'RECOVERY_DATA_MISMATCH')

    def test_lost_acknowledged_flush(self):
        f = self.fixture(3001)
        p = f['guest'] / 'recovery-0.img'
        p.write_bytes(bytes(512) + p.read_bytes()[512:])
        self.update_observations(f, 0)
        self.run_packet(f, 'RECOVERY_DATA_MISMATCH')

    def test_torn_witness(self):
        f = self.fixture(4001)
        self.run_packet(f, 'INCOMPLETE_WITNESS', json.dumps(f['packet'])[:-13])

    def test_incomplete_witness(self):
        f = self.fixture(4002)
        f['packet']['events'].pop()
        self.run_packet(f, 'INCOMPLETE_WITNESS')

    def test_missing_completion(self):
        f = self.fixture(4003)
        f['packet']['complete'] = False
        self.run_packet(f, 'INCOMPLETE_WITNESS')

    def test_duplicate_operation(self):
        f = self.fixture(5001)
        f['packet']['events'].insert(1, copy.deepcopy(f['packet']['events'][0]))
        self.renumber(f)
        self.run_packet(f, 'DUPLICATE_OPERATION')

    def test_conflicting_operation(self):
        f = self.fixture(5002)
        conflict = copy.deepcopy(f['packet']['events'][0])
        conflict['offset'] = 512
        f['packet']['events'].insert(1, conflict)
        self.renumber(f)
        self.run_packet(f, 'DUPLICATE_OPERATION')

    def test_reordered_epochs(self):
        f = self.fixture(6001)
        f['packet']['events'][4]['epoch'] = 1
        self.run_packet(f, 'EPOCH_ORDER')

    def test_mismatched_source(self):
        f = self.fixture(7001)
        f['packet']['source_sha'] = '0' * 40
        self.run_packet(f, 'SOURCE_SHA_MISMATCH')

    def test_mismatched_candidate(self):
        f = self.fixture(7002)
        f['packet']['candidate_sha'] = '0' * 40
        self.run_packet(f, 'CANDIDATE_SHA_MISMATCH')

    def test_mismatched_binary(self):
        f = self.fixture(7003)
        f['packet']['binary_sha256'] = '0' * 64
        self.run_packet(f, 'BINARY_HASH_MISMATCH')

    def test_acknowledged_unacknowledged_boundary(self):
        f = self.fixture(8001)
        events = f['packet']['events']
        events.insert(9, dict(seq=0, epoch=0, kind='ack', id='d'))
        self.renumber(f)
        self.run_packet(f, 'RECOVERY_DATA_MISMATCH')

    def test_unacknowledged_may_survive(self):
        f = self.fixture(8002)
        for epoch in (0, 1):
            p = f['guest'] / f'recovery-{epoch}.img'
            p.write_bytes(p.read_bytes()[:1536] + f['blocks'][3])
            self.update_observations(f, epoch)
        self.run_packet(f)

    def test_unacknowledged_flush_is_not_durable(self):
        f = self.fixture(8003)
        event = f['packet']['events'][8]
        event.update(id='unacked-flush', op='FLUSH', offset=0, length=0,
                     data_hex='', data_sha256=sha(b''))
        self.run_packet(f)

    def test_acknowledging_flush_requires_buffered_write(self):
        f = self.fixture(8004)
        f['packet']['events'][8].update(id='unacked-flush', op='FLUSH', offset=0,
                                      length=0, data_hex='', data_sha256=sha(b''))
        f['packet']['events'].insert(9, dict(seq=0, epoch=0, kind='ack', id='unacked-flush'))
        self.renumber(f)
        self.run_packet(f, 'RECOVERY_DATA_MISMATCH')

    def test_torn_recovery_data(self):
        f = self.fixture(9001)
        p = f['guest'] / 'recovery-0.img'
        data = bytearray(p.read_bytes())
        data[99] ^= 255
        p.write_bytes(data)
        self.update_observations(f, 0)
        self.run_packet(f, 'RECOVERY_DATA_MISMATCH')

    def test_stale_observation(self):
        f = self.fixture(9002)
        f['packet']['events'][10]['observations'][0]['data_sha256'] = '0' * 64
        self.run_packet(f, 'OBSERVATION_DIGEST')

    def test_internal_witness_rejected(self):
        f = self.fixture(9003)
        f['witness'] = f['guest'] / 'internal-witness.json'
        self.run_packet(f, 'WITNESS_NOT_EXTERNAL')

    def test_fifo_rejected_before_open(self):
        f = self.fixture(9004)
        p = f['guest'] / 'fifo'
        os.mkfifo(p)
        f['packet']['events'][10]['image'] = 'fifo'
        self.run_packet(f, 'REGULAR_FILE_REQUIRED')

    def test_symlink_escape(self):
        f = self.fixture(9005)
        (f['guest'] / 'escape').symlink_to(f['binary'])
        f['packet']['events'][10]['image'] = 'escape'
        self.run_packet(f, 'IMAGE_PATH')

    def test_live_claim_rejected(self):
        f = self.fixture(9006)
        f['packet']['claims']['guest_reset'] = True
        self.run_packet(f, 'LIVE_CLAIM')

    def test_duplicate_json_key(self):
        f = self.fixture(9007)
        raw = json.dumps(f['packet']).replace('"version": 1', '"version": 1, "version": 1')
        self.run_packet(f, 'DUPLICATE_JSON_KEY', raw)


if __name__ == '__main__':
    unittest.main()
