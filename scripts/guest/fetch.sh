#!/usr/bin/env bash
# Stage Debian tools from a package cache without installing them.
set -euo pipefail
if [[ $# != 2 ]]; then
    echo "usage: $0 DEB_CACHE NEW_PACKAGE_ROOT" >&2
    exit 2
fi
shopt -s nullglob
packages=("$1"/*.deb)
if (( ${#packages[@]} == 0 )); then
    echo "no Debian packages in $1" >&2
    exit 1
fi
mkdir -- "$2"
for package in "${packages[@]}"; do
    dpkg-deb -x "$package" "$2"
done
