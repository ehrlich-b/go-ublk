"""Read the lib-ublk quickstart files used by Hugo and the site checker."""
import hashlib
import re
import subprocess

LANGUAGES = (
    ("c", "C"), ("cpp", "C++"), ("rust", "Rust"), ("zig", "Zig"),
    ("go", "Go (cgo)"), ("python", "Python"), ("node", "Node.js / TypeScript"),
    ("lang", "lang"),
)
PENDING = "lib-ublk 0.3.0 isn't public yet, so there is no quickstart to run today."


def git_output(lib, *args):
    result = subprocess.run(["git", "-C", str(lib), *args], capture_output=True)
    if result.returncode:
        raise ValueError(f"expected a lib-ublk Git checkout: {lib} ({result.stderr.decode().strip()})")
    return result.stdout


def check_reference(lib):
    root = lib.resolve()
    git_root = git_output(lib, "rev-parse", "--show-toplevel").decode().removesuffix("\n")
    if root.as_posix() != git_root:
        raise ValueError(f"expected the root of a lib-ublk Git checkout: {lib}")

    markers = {"build.zig.zon", "src/ublk.h", "examples/README.md"}
    tracked = set(git_output(lib, "ls-tree", "-r", "-z", "--name-only", "HEAD", "--",
                             *sorted(markers), "examples/quickstart").decode().split("\0")) - {""}
    if not markers <= tracked:
        raise ValueError(f"expected a lib-ublk Git checkout with {', '.join(sorted(markers))}: {lib}")
    for name in sorted(tracked):
        path = lib / name
        if not path.is_file() or path.resolve() != root / name:
            raise ValueError(f"incomplete lib-ublk checkout; missing regular file: {path}")
    manifest = (lib / "build.zig.zon").read_text(encoding="utf-8")
    if not re.search(r"(?m)^\s*\.name\s*=\s*\.lib_ublk\s*,", manifest):
        raise ValueError(f"expected the lib_ublk package in {lib / 'build.zig.zon'}")


def check_directory(path):
    if path.is_symlink() or (path.exists() and not path.is_dir()):
        raise ValueError(f"expected a real quickstart directory: {path}")


def quickstarts(lib):
    check_reference(lib)
    root = lib / "examples/quickstart"
    check_directory(root)
    pages = []
    for slug, name in LANGUAGES:
        directories = [root / slug]
        if slug == "node":
            directories.extend((root / "typescript", root / "nodejs"))
        files = []
        for directory in directories:
            check_directory(directory)
            for path in sorted(directory.rglob("*")):
                if path.is_symlink():
                    raise ValueError(f"quickstart entries must not be symlinks: {path}")
                if not path.is_file():
                    continue
                data = path.read_bytes()
                source = data.decode("utf-8")
                if "\0" in source:
                    raise ValueError(f"quickstart entries must be text: {path}")
                files.append({
                    "path": path.relative_to(lib).as_posix(),
                    "source": source,
                    "sha256": hashlib.sha256(data).hexdigest(),
                })
        pages.append({"slug": slug, "name": name, "files": files})
    return {"pending": PENDING, "pages": pages}
