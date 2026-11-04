#!/usr/bin/env python3
"""Check the README excerpt and test an offline consumer of the committed archive."""
import io
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

root = Path(__file__).resolve().parents[2]
head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=root, text=True).strip()
archive = subprocess.check_output(["git", "archive", head], cwd=root)

with tempfile.TemporaryDirectory(prefix="ublk-creation-consumer-") as tmp:
    tmp = Path(tmp)
    source = tmp / "source"
    source.mkdir()
    with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
        tar.extractall(source, filter="data")
    module = re.search(r"^module\s+(\S+)", (source / "go.mod").read_text(), re.M).group(1)
    example_source = (source / "examples/create-context/consumer.go").read_text()
    test_source = (source / "examples/create-context/consumer_test.go").read_text()
    for text in (example_source, test_source):
        if f'"{module}"' not in text or re.search(r'"[^"\n]*/internal(?:/|\")', text):
            raise SystemExit("example imports do not match the public module")
    example = example_source.split("// begin README creation example\n", 1)[1].split(
        "// end README creation example\n", 1
    )[0]
    readme = (source / "README.md").read_text()
    excerpt = readme.split("<!-- begin creation example -->\n```go\n", 1)[1].split(
        "```\n<!-- end creation example -->", 1
    )[0]
    if excerpt != example:
        raise SystemExit("README creation example differs from the external consumer")
    # Keep the original working-tree documentation check as well as the archive check.
    working_example = (root / "examples/create-context/consumer.go").read_text().split(
        "// begin README creation example\n", 1
    )[1].split("// end README creation example\n", 1)[0]
    working_readme = (root / "README.md").read_text().split(
        "<!-- begin creation example -->\n```go\n", 1
    )[1].split("```\n<!-- end creation example -->", 1)[0]
    if working_readme != working_example:
        raise SystemExit("README creation example differs from the external consumer")
    consumer = tmp / "consumer"
    consumer.mkdir()
    for name in ("consumer.go", "consumer_test.go"):
        shutil.copyfile(source / "examples/create-context" / name, consumer / name)
    shutil.copyfile(source / "go.sum", consumer / "go.sum")
    (consumer / "go.mod").write_text(
        f"module example.com/creation-consumer\n\ngo 1.25\n\nrequire {module} v0.0.0\n\n"
        f"replace {module} => {source}\n"
    )
    env = os.environ.copy()
    env.update(GOPROXY="off", GOSUMDB="off", GOWORK="off", GOTOOLCHAIN="local")
    print(f"README excerpt matches archive {head}; running separate public consumer preflight", flush=True)
    result = subprocess.run(["go", "test", "-p", "1", "-mod=mod", "-count=1", "-run", "^TestPreflight$", "-v", "./..."],
                            cwd=consumer, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    print(result.stdout, end="")
    if result.returncode or "--- PASS: TestPreflight" not in result.stdout:
        raise SystemExit("consumer preflight failed or was not selected")
