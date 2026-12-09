"""Read the lib-ublk quickstart files used by Hugo and the site checker."""
import hashlib

LANGUAGES = (
    ("c", "C"), ("cpp", "C++"), ("rust", "Rust"), ("zig", "Zig"),
    ("go", "Go (cgo)"), ("python", "Python"), ("node", "Node.js / TypeScript"),
    ("lang", "lang"),
)
PENDING = "This quickstart lands with lib-ublk 0.3.0."


def quickstarts(lib):
    if not lib.is_dir():
        raise ValueError(f"lib-ublk tree is not a directory: {lib}")
    root = lib / "examples/quickstart"
    for path in (root.parent, root):
        if path.is_symlink():
            raise ValueError(f"quickstart directories must not be symlinks: {path}")
    pages = []
    for slug, name in LANGUAGES:
        directories = [root / slug]
        if slug == "node":
            directories.extend((root / "typescript", root / "nodejs"))
        files = []
        for directory in directories:
            if directory.is_symlink():
                raise ValueError(f"quickstart directories must not be symlinks: {directory}")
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
