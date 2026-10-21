# Recovery command adapter

`nice -n 10 python3 tools/qualification/pm_gate.py selftest --kind recovery`
checks the evidence contract with synthetic inputs and corruptions.

Supply an external frozen JSON manifest with version 1, kind `recovery`,
nonempty `inputs` (path/sha256), `snapshots` (path/full head/tree/branch), and
`jobs` (unique id/argv/cwd/env/timeout/expected_exit, optional outputs containing file paths, plus diagnostic for any
expected failure). Commands are trusted operator inputs. Inspect all argv and
any shell programs before execution; this tool is not a sandbox. Keep the
manifest, private workspaces, caches and output outside the source checkout.
The caller supplies isolation and bounds package concurrency.

`run --kind recovery --manifest PATH --out DIRECTORY` validates frozen inputs
and clean Git snapshots, executes every command with an explicit environment,
records combined stdout/stderr, exit status, elapsed time, timeout and copies of declared output files with hashes, and
validates inputs again. A timeout kills the process group and fails the packet.
Every attempt gets a fresh execution directory, including unsuccessful attempts.
An expected nonzero exit is classified as `reproduced_failure`; it never means
the original check passed. Launch errors and absent prerequisites fail closed.

`check --kind recovery --manifest PATH --packet DIRECTORY` validates the exact
inventory and raw log hashes, then reexecutes every command in a fresh verification
packet. It cannot reconstruct an uncaptured historical environment or confer
product acceptance. The adapter itself requires independent assessment before
it becomes an authoritative acceptance checker.
