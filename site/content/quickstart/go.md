---
title: "Go (cgo) quickstart"
linkTitle: "Go (cgo)"
weight: 5
notoc: true
---

3. Build with `CGO_ENABLED=1 CGO_CFLAGS="-I$sdk/include" CGO_LDFLAGS="-L$sdk/lib" go build -o ublk-ram .`.
4. As root in the VM, set `sdk` to the extracted SDK path and run `LD_LIBRARY_PATH="$sdk/lib" ./ublk-ram` from the example directory.
