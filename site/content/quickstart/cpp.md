---
title: "C++ quickstart"
linkTitle: "C++"
weight: 2
notoc: true
---

3. Build with `c++ -std=c++17 -I "$sdk/include" ./*.cc "$sdk/lib/libublk.a" -pthread -o ublk-ram`. Use `./*.cpp` if the example uses the `.cpp` extension.
4. Run `./ublk-ram` as root in the VM from the example directory.
