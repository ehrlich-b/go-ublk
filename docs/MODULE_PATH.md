# Module path migration

Source uses the module path `ublk.ehrlich.dev/go-ublk`. The repository, issues
and tags are at [GitHub](https://github.com/ehrlich-b/go-ublk). The vanity path
keeps application imports independent of the source host.

The first release on the new path is **v0.3.0**, tagged November 1, 2026. It has
been in the public Go module index since November 11, 2026 (UTC).

For an application, replace every import prefix of the previous GitHub module
path, `github.com/ehrlich-b/go-ublk`, with `ublk.ehrlich.dev/go-ublk`, then run
`go get ublk.ehrlich.dev/go-ublk@v0.3.0`, `go mod tidy` and the application's
tests. Commit go.mod and go.sum. Go types from the two module paths are
distinct: update dependencies that expose those types together, and remove
old-path requirements or replacements after migration.

Existing v0.1.0/v0.2.0 versions keep their old paths and checksums. Do not
retag them or request them under the vanity path.

The site section and its descendants return early HTML head metadata mapping
`ublk.ehrlich.dev/go-ublk` to `https://github.com/ehrlich-b/go-ublk.git` using
Git. The normal documentation page also serves `?go-get=1`; no redirect or
separate server is needed. Matching `go-source` metadata links directories,
files and line numbers to GitHub's main branch. The HTTPS endpoint must be
accessible without login. The source link remains visible to human readers.

Build with `make site`, then run `python3 site/check-links.py site/public`
and `python3 site/check-module-path.py site/public`. Package with
`bash site/deploy.sh package`; the ship command deploys the static release to
`/var/www/ublk` on `104.131.94.68`. Packaging does not deploy it. These checks
exercise built HTML, not the live HTTPS endpoint or a release's kernel
qualification. See [Go's module discovery rules](https://go.dev/ref/mod#vcs-find).
