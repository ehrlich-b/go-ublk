---
title: "Python quickstart"
linkTitle: "Python"
weight: 6
notoc: true
---

3. Use Python 3 and the `ctypes` binding under `$sdk/share/libublk/python`. The SDK supplies the compiled library.
4. As root in the VM, set `sdk` to the extracted SDK path and run `PYTHONPATH="$sdk/share/libublk/python" LIB_UBLK_LIBRARY="$sdk/lib/libublk.so" python3 ./ram.py`. Use the example’s Python entry point if its filename differs.
