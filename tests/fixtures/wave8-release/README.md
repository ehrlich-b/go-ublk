# Wave 8 row 15: release evidence consumer

This is an offline evidence consumer, not a kernel runner or release action.
The product candidate is pinned to `04d2988d7a95fe582b7b06a27edd6e9fa51379f0`,
Git tree `12c51a58effdc909d244c8da04f9fc941fe72512`. The later consumer commits
are separate working state. No candidate, source, executable or policy pin is
silently advanced. New candidate qualification needs a new explicitly reviewed
input and fresh receipts.

`policy.json` is the immutable policy extraction, checked against its own SHA256
and committed source anchors. The eligibility command exports the full source
inventory and a file/line/hash trace for each of the 26 selected kernel rows and
14 required native model rows. It leaves expected executable hashes empty:
observed hashes cannot qualify themselves. Root/kernel, minimum Go 1.25, native
arm64, broad matrix and shipped systemd evidence were not supplied on this Mac.

`packet.json` and `events.json` are hand-built consumer fixtures. They are not
captured Linux results. Generated fixture directories have `FIXTURE-ONLY.txt`,
and fixture contamination forces HOLD even when all parser cells pass.
Fixture success certifies this consumer only. The actual data-empty decision is
always emitted separately from synthetic parser verdicts.

## Safe offline commands

```sh
python3 -B -m unittest discover -s tests -p 'test_wave8_release*.py' -v
python3 -B scripts/wave8-release-evidence.py fixture --out .scratch/release-evidence
python3 -B scripts/wave8-release-evidence.py eligibility --out .scratch/identity-template
python3 -B scripts/wave8-release-evidence.py history --out .scratch/history-replay
python3 -B scripts/wave8-release-evidence.py evaluate --identity .scratch/identity.json --receipts .scratch/supplied --out .scratch/supplied-decision
python3 -B scripts/wave8-release-evidence.py archive --identity .scratch/identity.json --root .scratch/supplied --out .scratch/archive-decision
```

Output directories must be new, under this clone's `.scratch`, and outside
supplied input directories. Existing outputs are refused. Nothing is downloaded,
no supplied command or harness module is executed, and no input is rewritten.
Archive file hashes are retained even on malformed JSON, missing files or stale
binary errors. Absolute paths, parent traversal, noncanonical paths, symlinks,
nonregular files, duplicate JSON keys and changed inventories are rejected.
Text parsing is capped at 16 MiB per file; larger images are streamed for hashing.

Exit 0 from `fixture` means consumer readiness only. Exit 0 from `archive` means
archive/hash admission only. `evaluate` exits 1 for HOLD, 0 only for eligibility
for Bryan's decision, and 2 for command/policy errors. No exit code authorizes a
release or substitutes for an actual mandatory test row.

## Actual kernel packet format

Stage immutable copies under `.scratch/supplied/<kernel-slot>/`. Slots are exactly
`6.8`, `6.12`, `7.0`, `7.2.6`, `7.2.9`, `7.3-rc3`. Distro suffixes are supported;
7.2 patch revisions and 7.3-rc3 remain exact. The existing packet produces:

- `commit.txt`, `kernel.txt`, `go.txt`, `io-uring-disabled.txt`, `binaries.sha256`;
- `suite-list.txt`, `suite.jsonl`, `unit.log`, `race.log` and three fuzz logs;
- `packet.log`, `zero-copy-qualified.txt`, `loop-N.log`, `loop-N-resources.json`;
- before/after/new dmesg, `remaining-char.txt` and `remaining-block.txt`.

All 26 selected suite rows must appear in registration order, exactly once.
Only resize and the two zero-copy rows may skip, with a kernel-feature reason;
a host prerequisite skip is not feature qualification. Optional skips leave that
feature REQUIRED-UNRUN. Integrity, baseline cleanup and recovery failures hold the
candidate. Loop summaries must include positive acknowledged writes, allocation
retention, the mounted detach/crash result and every expected process/resource
record. The final process assertion is bound to the pinned runner and successful
finish; initial fd/map observations do not prove zero total runtime resources.
Wrapped/inconsistent dmesg, any new narrow-packet warning, or retained devices
fails acceptance. A success exit with missing rows or zero tests cannot pass.

The original runner does **not** retain launcher duration or a source-clean/native
attestation. Supply a separate, immutable `packet-provenance.json` from the actual
coordinator launch; absence leaves `launcher_budget` REQUIRED-UNRUN. Do not invent
it after the fact. Schema 1 contains the binding below plus `status: COMPLETE`,
`returncode: 0`, measured positive `elapsed_seconds <= 1620`, `deadline_seconds:
1620`, `disposable/source_clean/native: true`, and `runner_sha256` /
`loop_runner_sha256` from the pinned policy traces. This checks recorded launcher
assertions; it does not authenticate a machine or replace a kernel run.

The identity template contains candidate commit, Git tree, canonical source-file
SHA256 inventory/fingerprint, architecture, policy SHA256 and expected binaries.
Record the expected hashes independently for this exact candidate, at least
`ublk-loop` and `ublk-suite`, before evaluation. The template's informational
missing-binary status should be updated when those expectations are supplied.
Changing either source identity or one executable byte invalidates inheritance.

The existing dispatch closeout is supported with `--closeout-manifest`. Its fixed
manifest/source/binary/command/suite/dmesg/cleanup checks are retained, with an
additional check of every pinned suite registration and nonzero model/package
logs. Its complete unfiltered suite is not a mounted loop/systemd receipt. The
original closeout's documented zero-copy diagnostic classification is retained;
the v03 selected packet has no warning waiver.

## Performance and historical arithmetic

`--performance` requires the original frozen closeout manifest and actual
`performance.json`, schedule, lifecycle, sample, raw fio/CPU files and command
journal. The consumer checks candidate identity, quiet-window attestation,
disjoint CPUs, effective geometry, semantics, completed-I/O/rate/runtime
agreement, complete histograms and pilot/interleaved A/A noise. It never imports
modules from the supplied benchmark harness. No independent raw CPU interval
oracle was staged; derived `valid=true` is insufficient, so CPU/parity remains
REQUIRED-UNRUN. Missing or failing optional performance does not erase independent
correctness results or hold a correctness release that makes no new performance
claim. Goroutine remains the default.

The historical replay reads committed published means and their manifest, not
fresh benchmark data. Go null inline's 750904.23 versus Rust's 751428.28 has a
strict deficit of 524.05 IOPS; the integer 750904/751428 comparison is also below
the bound. A rounded parity assertion is rejected. RAM read/write losses are
recomputed with Decimal and independently checked with Fraction. Published
means have two-decimal precision; per-run raw samples were not staged, and the
historical quiet-window flag is false. None of this qualifies current parity.

## Supplied-data archive format

`archive.json` schema 1 contains:

- `binding`: candidate, Git tree, source fingerprint, architecture, expected
  binary map and policy SHA256;
- `files`: every other relative file name to its exact SHA256 (never itself);
- `kernels`: all six unique, nonoverlapping slot-to-directory references.

Every referenced file is checked, including on missing-kernel/stale-binary error
paths, and every observed hash is preserved in the verdict. Extra unreferenced
files also fail. Archive admission is separate from correctness qualification.

## Supplemental qualification input

The old receipts do not cover all retained policy gates. `--qualifications DIR`
accepts an immutable `qualification.json` schema 1 with the same binding,
`raw_sha256` covering every other file, and a `gates` object. Missing gates remain
REQUIRED-UNRUN. A `PASS` checklist alone is never consumed.

- `release_check`: ordered `commands` for format, vet, unit, race, the four named
  release fuzz targets, and suite-build. Each records exact command, returncode,
  measured elapsed seconds and raw log reference. Unit/race logs need all 14
  named models, not only a package exit. Fuzz needs >=60 seconds and nonzero
  executed inputs. `go_file`, `native: true`, `status: COMPLETE` and exact
  `suite_binary_sha256` are required. Raw child stdout/stderr is distinct from
  Make's printed command lines. Exact supported command vectors are in
  `qualification_release_check`; the consumer never executes those vectors.
- `broad_kernel_matrix`: original `matrix_file` with this candidate's full SHA,
  plus `run_evidence` for all 47 retained B rows in pinned FEATURES.md. Every
  reference has a same-candidate binding and a directory containing full pinned
  `suite-list.log`, `suite.log`, before/after/delta dmesg and cleanup JSON. Raw
  suite/aggregate results must agree; baseline cleanup cannot become an allowed
  feature skip. Documented broad-matrix zero-copy diagnostics remain distinct
  from the stricter narrow-packet scanner.
- `native_arm64`: independent exact arm64 `identity`, `kernel_slot`, and packet
  `directory`. Source/policy pins must match; native Linux arm64 metadata, actual
  model/race/kernel/loop results and launcher provenance are required. An amd64
  run or cross-build cannot substitute.
- `shipped_systemd`: `unit_files` hashes for the shipped mount/service and a raw
  `results_file` JSONL with ordered mounted/writer, mounted/crash,
  mounted/upgrade and mounted/shutdown-reboot results. Every row must pass with
  positive duration/writes, zero I/O errors, acknowledged byte comparison,
  verified cleanup and use of the exact shipped units.
- `constructor_kernel_fault_injection`: raw `results_file` rows for late START,
  late END_RECOVERY, held-handler cleanup and pre-queue control failure. Each
  needs actual fault injection, positive verified control outcomes, final-outcome
  reconciliation, retained storage until verified cleanup and zero I/O errors.
  The pre-queue case explicitly starts no backend users.

Supplemental inputs are producer assertions plus hash-bound raw results; the
consumer does not authenticate their origin. Their fixture labels also force
HOLD. Even fully eligible evidence only invites Bryan's policy/release decision.

## Local vs external completion

The report separates correctness, performance, support scope and release policy.
The six-kernel packet does not replace the broad mainline/distro matrix or shipped
systemd shutdown/reboot gate. Native constructor models do not establish real
late control outcomes. Concurrent resize remains explicitly unsupported.
Fresh native minimum-Go/arm64 and every unmet ownership gate remain explicit.
The absent sibling SECOND-OPINION.md and V1.md are recorded REQUIRED-UNRUN, never
replaced with dirty files or fresh upstream data.

`coordinator-commands.md` in each decision package includes concrete carrier
preparation and exact offline non-root `make -j1 release-check` commands for forge,
private absolute cache paths, the one-heavy-lease/two-thread contract, and carrier
bundle/handoff instructions. Root/kernel gates stay REQUIRED-UNRUN. Bryan chooses
any tag, release, supported-use restriction or publication. This row commits
locally only and never pushes.
