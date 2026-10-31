# Bounded semantic traces

Run the eight tests without ublk hardware:

```
nice -n 10 env GOMAXPROCS=2 go test -p 2 -count=1 -run '^TestOracle' ./examples/ublk-snapshot ./internal/queue
```

`mutants.json` maps each distinct bounded history to its named consuming Go test,
source file and one semantic mutation. Snapshot tests compare flat byte arrays;
queue tests use explicit completion counts and ownership transitions. The queue
stepper uses the existing fake ring's SQE storage, without starting an engine
thread or making ring syscalls. A shared-memory payload avoids user-copy syscalls
in the completion count table; the mode's short-count rules still apply.

After committing, execute the adapter with an output directory outside this
checkout:

```
nice -n 10 python3 test/oracles/check.py --out /absolute/path/to/evidence
```

The adapter archives committed HEAD, runs each test separately on the original
and exactly one mutated source, and requires a named test failure containing an
`oracle:` assertion. Build failures, timeouts, missing tests and unrelated test
failures do not count as kills. It accepts a separate `--mutants` manifest, checks
unique anchors, caps Go workers, preserves every source copy and log, and emits
one integrated JSON packet with source/oracle/corpus hashes. No original file is
changed. The eight source mutations are hypotheses, not reported product defects.

One bounded packet exhausts this corpus. Further generation must stop after two
consecutive packets produce neither a new killed mutant nor a reproduced defect.
Repeated validation of this fixed packet is not a new generation packet. No
provider, kernel, release or performance claim follows from these checks.

`independent-mutants.json` supplies eight separately derived semantic faults and
one equivalent benign transformation per family. `frozen-contracts.json` pins the
retained source commit, trace bytes, original manifest and original adapter hash.
The original hashes remain historical provenance. The module path migration
records separate current hashes for affected Go inputs; the adapter derives
each from the retained bytes using only the declared import path substitution.
The queue adapter also has a release input pinned to commit `905f3d4`, which includes later FUA, integrity, and observer changes. Its current bytes must equal that committed input with only the module path substituted; the historical registry remains unchanged. It rejects semantic changes even if the current hash is updated to match. For each
family the adapter runs the original, benign transformation and violating
transformation in separate archived trees; only the declared assertion in the
named fixture may kill the fault. Every attempted execution and failed result
is retained. Exit statuses alone never establish a kill.

```
nice -n 10 python3 test/oracles/check.py --mutants test/oracles/independent-mutants.json --out ../evidence/independent-mutants
nice -n 10 python3 test/oracles/check.py --selftest --out ../evidence/checker-controls
nice -n 10 python3 -O test/oracles/check.py --selftest --out ../evidence/checker-controls-optimized
nice -n 10 python3 test/oracles/check.py --mutants test/oracles/independent-mutants.json --verify /absolute/path/to/packet.json
```

Verification checks the current committed candidate, source archive, manifest,
adapter, contracts, all extracted inputs, argv, working directories, exit status,
and execution logs. The synthetic selftests construct their own contracts,
Go source, original/benign/failing executions and invalid manifests and packets.
They include missing families, stale hashes, compilation errors, timeouts,
unrelated failures, skipped or absent tests, and faults that survive. Python
optimization cannot disable any validation. This is device-free qualification
of a fixed set of assertions, with no kernel or performance qualification.
