---
title: "Zig quickstart"
linkTitle: "Zig"
weight: 4
notoc: true
---

3. Build with `zig build --search-prefix "$sdk" -Doptimize=ReleaseSafe`.
4. As root in the VM, set `sdk` to the extracted SDK path and run `LD_LIBRARY_PATH="$sdk/lib" ./zig-out/bin/ublk-ram`. Use the executable name from `build.zig` if it differs.
