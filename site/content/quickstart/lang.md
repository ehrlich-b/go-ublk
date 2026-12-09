---
title: "lang quickstart"
linkTitle: "lang"
weight: 8
notoc: true
---

3. Set `LANG_COMPILER` to your lang compiler. Generate LLVM IR with `LANGOS=linux LANGBE=llvm "$LANG_COMPILER" ./*.lang -o ram.ll`. Link the IR and the example’s C support with `clang -I "$sdk/include" ram.ll support.c "$sdk/lib/libublk.a" -pthread -o ublk-ram`.
4. Run `./ublk-ram` as root in the VM from the example directory.
