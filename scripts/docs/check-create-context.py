#!/usr/bin/env python3
"""Check the README excerpt and compile it as a separate offline consumer."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

root = Path(__file__).resolve().parents[2]
source = (root / "examples/create-context/consumer.go").read_text()
example = source.split("// begin README creation example\n", 1)[1].split(
    "// end README creation example\n", 1
)[0]
readme = (root / "README.md").read_text()
start = "<!-- begin creation example -->\n```go\n"
end = "```\n<!-- end creation example -->"
excerpt = readme.split(start, 1)[1].split(end, 1)[0]
if excerpt != example:
    raise SystemExit("README creation example differs from the external consumer")

with tempfile.TemporaryDirectory(prefix="ublk-creation-consumer-") as tmp:
    consumer = Path(tmp)
    shutil.copyfile(root / "examples/create-context/consumer.go", consumer / "consumer.go")
    shutil.copyfile(root / "examples/create-context/consumer_test.go", consumer / "consumer_test.go")
    shutil.copyfile(root / "go.sum", consumer / "go.sum")
    (consumer / "go.mod").write_text(
        "module example.com/creation-consumer\n\ngo 1.25\n\n"
        "require github.com/ehrlich-b/go-ublk v0.0.0\n\n"
        f"replace github.com/ehrlich-b/go-ublk => {root}\n"
    )
    env = os.environ.copy()
    env.update(GOPROXY="off", GOSUMDB="off", GOWORK="off", GOTOOLCHAIN="local")
    print("README excerpt matches; compiling separate public consumer and running preflight", flush=True)
    subprocess.run(["/usr/local/go/bin/go", "test", "-p", "1", "-mod=mod", "-count=1", "-run", "^TestPreflight$", "-v", "./..."],
                   cwd=consumer, env=env, check=True)
