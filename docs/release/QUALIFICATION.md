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
