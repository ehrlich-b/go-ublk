# Offline qualification gaps

Create an obligation ledger without contacting any service:

```sh
nice -n 10 python3 scripts/release/qualification_gaps.py \
  --packet /absolute/path/to/immutable-packet \
  --expected-head FULL_FINAL_SOURCE_SHA --offline \
  --out /absolute/path/to/new-ledger.json
```

The output must be new and outside the source and packet directories. Exit 1
means HOLD, including when the local install passed. The final source SHA is
an independent input, not inferred from mutable packet claims. No service is
contacted, no listener is started, and no device operation is performed.

The ledger has a row for each original release acceptance item A1–A4, every
named upstream prerequisite, lifecycle, benchmark and the missing reset.
It retains all rows even when a packet is missing or corrupt. Original
checksums, history and policy are checked without using original absolute
cache paths. The complete shipped mainline/distro scope is authoritative;
an abbreviated dispatch matrix cannot override it. No policy, exception,
fsync, cap or persistence requirement changes.

Optional `qualification-evidence.json` has `final_sha` and an `obligations`
object with exactly those row IDs. Each record requires `identities` containing
`final_sha`, `source_sha256`, `binary_sha256`, `toolchain_sha256` and
`dependency_sha256` (the hash of `dependency-inputs.json`). It also requires
`status: accepted`, `provenance: measured`, `synthetic: false`, and `evidence`,
`acceptance`, `kernel`, `image`, `corpus` references. A reference is a relative
`path` plus its SHA-256 digest; escaping paths and symlinks outside the packet
are rejected. The evidence JSON repeats the three kernel/image/corpus digests.
Acceptance JSON binds the evidence digest and identities to `accepted_by`.
Matrix records additionally identify every required kernel and carry matching
records for each run. Lifecycle, benchmark, endpoint and reset payload fields
are exercised in `test_qualification_gaps.py`.

`evidence_format_valid` and `format_valid` mean structural consistency only.
Unsigned acceptance claims cannot establish authentic provenance. This offline
tool has no acceptance trust root and cannot issue release-qualified status;
even a structurally complete fixture remains HOLD. The original `qualify`
command and its blockers remain unchanged. A future authorization mechanism
would require separately accepted live packets and an authenticated trust
policy, without relaxing the original checks.

Synthetic positive and mutation controls test this format and its rejection
paths only. They neither supply live evidence nor make performance claims.
The retained historical archive and a newly staged candidate must remain
distinct: evidence at an earlier source SHA does not qualify a later commit.

Run the device-free regression with a scratch directory outside the checkout:

```sh
nice -n 10 env TMPDIR=/absolute/path/to/scratch PYTHONDONTWRITEBYTECODE=1 \
  python3 -m unittest discover -s scripts/release -p 'test_*.py' -v
```

The synthetic controls remain in the printed scratch directory for inspection.

Dependency provenance requires exactly one row for each of `v0.28.0.mod`,
`v0.28.0.info`, and `v0.28.0.zip`. The historical `input` path identifies a
basename; it is never opened. Each basename binds only to
`proxy/golang.org/x/sys/@v/<basename>` in the packet. That file's digest,
row `sha256`, and its unique `SHA256SUMS` entry must agree. Duplicate basenames,
omissions, unexpected names, conflicting hashes and missing checksum rows fail.

The `pm-go-ublk-file-durability` evidence payload uses schema
`pm-go-ublk-file-durability/v1`. Its top-level fields are exactly `schema`,
`kernel_sha256`, `image_sha256`, `corpus_sha256`, and the fields below. The
three digests retain the enclosing record's kernel/image/corpus linkage.
Every completed exercise has exactly `status: completed`, `measurements`,
and `evidence`. The latter references a separate JSON result with exactly
`schema` (the same version), `identities` (all five enclosing identities),
`exercise` (the exercise name below), and `measurements` (identical typed
values). A reference always has a packet-relative `path` and SHA-256. Thus
bare digests, labels, nulls, missing measurements and stale source/binary
bindings cannot stand in for exercise results. Counts, durations, deadlines
and exits are integers, never booleans. All fields in each row are required.

| Payload field / exercise | Measurements and requirements |
| --- | --- |
| `mounted_io` | Nonempty `filesystem`, `mounted: true`, `verified_operations >= 1`, bounded `concurrency >= 2`, `duration_seconds >= 1`, `io_errors: 0`, `mismatches: 0`. |
| `modes` | Exactly `sparse`, `discard`, `write_zeroes`, `read_only`, `copy`, `zero_copy`. Each completed mode has `verified_operations >= 1`, `mismatches: 0`; `read_only` also has `writes_rejected >= 1`. The reference `copy` path must complete. |
| `flush_fua` | `flush_acknowledged`, `flush_verified`, `fua_acknowledged`, `fua_verified` are positive; acknowledged and verified counts agree for each operation; `lost_acknowledged: 0`. Both `flush_semantics` and `fua_semantics` equal `acknowledged-data-survives-tested-events`. |
| `events` | Separate `daemon_crash`, `recovery`, `upgrade`, `guest_reset` exercises, each with `cycles >= 1`, `verified_operations >= 1`, `lost_acknowledged: 0`, `io_errors: 0`, and positive integer `flush_acknowledged`, `flush_verified`, `fua_acknowledged`, `fua_verified` with matching acknowledged/verified counts. These scopes cannot substitute for each other. |
| `physical_cache_loss` | Either an exercise with the same event measurements, or exactly `status: untested` and a nonempty `reason`. Untested physical cache loss is allowed; it cannot grant a power-loss guarantee. |
| `teardown` | Nonempty `systemd_ordering`; `pending_io >= 1`; nonnegative `stop_elapsed_ms` and `teardown_elapsed_ms` within positive `stop_deadline_ms` and `teardown_deadline_ms`; `fsck_exit: 0`; positive `fd_before`, `processes_before`, `devices_before`; nonnegative `fd_after <= fd_before`, `processes_after: 0`, `devices_after: 0`. |
| `soak` | `duration_seconds >= 14400`, `verified_operations >= 1`, `crash_cycles >= 1`, `upgrade_cycles >= 1`, `io_errors: 0`, `mismatches: 0`. |

A mode may instead contain exactly `status: unsupported`, nonempty `reason`,
and `evidence`. Its bound result measurements must be exactly
`{"unsupported_reason": "<same reason>"}` and carry its mode name and all
identities. Unsupported requires evidence; it does not mean unrun. Required
exercises explicitly marked `missing` or `unrun` remain gaps with
`evidence_format_valid: false`, even when accompanied by a reason. Unsupported
is invalid for required non-mode exercises and for the reference copy path.
Unknown states, versions and extra fields fail.

The other required payload fields are:

- `external_witness`: reference to JSON with exactly `schema`, `identities`,
  `location: outside-guest-and-daemon`, `flush_acknowledged`,
  `fua_acknowledged` (positive integers matching `flush_fua`), and positive
  integer `wrong_offset_exit` and `lost_flush_exit` proving the negative
  controls detected their faults. Required `event_evidence_sha256` maps exactly
  the four event names to their bound result digests, linking the witness to
  each crash/recovery/upgrade/reset result. Location and identity claims are structural,
  not authenticated proof of where a witness ran.
- `serial_log`: hash-bound nonempty serial log for teardown.
- `original_failure_history`: hash-bound copy of the full shipped
  `site/content/guide/kernel-bugs.md`; the packet integrity checks separately
  retain the complete shipped matrix, runs detail, skips and exceptions.
- `independent_oracle`: reference to JSON with exactly `schema`, `identities`,
  positive integer `verified_operations`, and integer `mismatches: 0`.
- `supported_persistence`: exactly nonempty `text` stating the supported
  persistence guarantee, `scope: ["daemon_crash", "recovery", "upgrade",
  "guest_reset"]`, and `power_loss_guarantee: false`. This version does not
  accept power-loss guarantees, even if a physical-cache-loss exercise exists.

Together these fields cover the mounted-file/mode exercise, external durability
witness and fault controls, systemd/teardown/history/four-hour soak, and oracle
and persistence statement. The original file adapter remains unchanged. The
fixture helper and `test_qualification_file_evidence.py` supply synthetic format
controls only. A complete fixture remains HOLD with `release_qualified: false`;
format validation cannot establish authentic provenance or live qualification.
