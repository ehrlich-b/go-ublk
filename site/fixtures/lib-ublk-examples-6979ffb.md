# RAM examples

Run these commands from the repository root on 64-bit Linux with Zig 0.15.2,
Rust and Cargo 1.85.1, Clang, a C++17 compiler and `ar` on PATH. They use the
existing RAM examples; tests exercise binding contracts or fake transport without
opening a device. Build outputs stay in `.scratch` or Zig's ignored output.

## Rust

Build:
```sh
nice -n 10 cargo build --offline --locked --manifest-path bindings/rust/Cargo.toml --example ram
```
Test (the native contract double does not test kernel I/O):
```sh
mkdir -p .scratch/example-contract && clang -std=c11 -I src -c bindings/tests/contract.c -o .scratch/example-contract/contract.o && ar rcs .scratch/example-contract/libublk_binding_test.a .scratch/example-contract/contract.o && LIB_UBLK_TEST_LIB_DIR="$PWD/.scratch/example-contract" nice -n 10 cargo test --offline --locked --manifest-path bindings/rust/Cargo.toml --workspace
```

## Zig

Build:
```sh
nice -n 10 zig build bindings-linux --prefix .scratch/examples
```
Test (the binding uses the core fake transport):
```sh
nice -n 10 zig build test-bindings
```

## C++

Build:
```sh
nice -n 10 zig build bindings-linux --prefix .scratch/examples
```
Test (the C contract double does not test kernel I/O):
```sh
mkdir -p .scratch/example-contract && clang -std=c11 -I src -c bindings/tests/contract.c -o .scratch/example-contract/contract.o && clang++ -std=c++17 -fno-exceptions -I src -I bindings/cpp bindings/cpp/tests.cc .scratch/example-contract/contract.o -o .scratch/example-contract/cpp-test && nice -n 10 .scratch/example-contract/cpp-test
```

## C

Build:
```sh
nice -n 10 zig build --prefix .scratch/examples
```
Test (native RAM backend under ASan/UBSan):
```sh
nice -n 10 bash scripts/sanitize-ram.sh
```

Go and Python have RAM examples and device-free binding tests; see their
[Go](../bindings/go/README.md) and [Python](../bindings/python/README.md)
READMEs. [lang](../bindings/lang/README.md) has a single-queue RAM example
and contract tests with its existing LLVM compiler. Their device runs need
additional qualification.

## Device runs

The following create `/dev/ublkb*` and were **not run** in this validation.
Use only in a suitable disposable Linux guest with the ublk driver and required
permissions, after building the examples above. Device IDs are assigned by the
kernel; stop each server cleanly before starting another.

```sh
.scratch/examples/bin/ublk-ram --seconds 10
.scratch/examples/bin/ublk-cpp-ram --seconds 10
.scratch/examples/bin/ublk-zig-ram --seconds 10
bindings/rust/target/debug/examples/ram --seconds 10
```
