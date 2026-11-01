# Module path migration

Current source uses `ublk.ehrlich.dev/go-ublk`. The repository, issues and tags
are at [GitLab](https://gitlab.com/ehrlich-b/go-ublk). The vanity path keeps
application imports independent of the source host.

The first planned tag on the new path is **v0.3.0**. It is not published by
this source change. Publish the HTTPS metadata before the tag, then verify
`go mod download -json ublk.ehrlich.dev/go-ublk@v0.3.0` from an empty module
cache with the public Go proxy and checksum database enabled. Also check
`GOPROXY=direct` without a local replacement. Until those checks pass, report
public installation as unavailable.

For an application, replace every import prefix
the previous GitHub module path with `ublk.ehrlich.dev/go-ublk`, then, after
publication, run `go get ublk.ehrlich.dev/go-ublk@v0.3.0`, `go mod tidy` and
the application's tests. Commit go.mod and go.sum. Go types from the two
module paths are distinct: update dependencies that expose those types
together, and remove old-path requirements or replacements after migration.

Existing v0.1.0/v0.2.0 versions keep their old paths and checksums. Do not
retag them, request them under the vanity path, or claim this migration makes
the suspended GitHub origin accessible.

The site section and its descendants return early HTML head metadata mapping
`ublk.ehrlich.dev/go-ublk` to `https://gitlab.com/ehrlich-b/go-ublk.git` using
Git. The normal documentation page also serves `?go-get=1`; no redirect to
GitLab or separate server is needed. Matching `go-source` metadata links
directories, files and line numbers to GitLab's main branch. The HTTPS endpoint must be accessible
without login. The source link remains visible to human readers.

Build with `make site`, then run `python3 site/check-links.py site/public`
and `python3 site/check-module-path.py site/public`. Package with
`bash site/deploy.sh package`; the existing ship command deploys the static
release to `/var/www/ublk` on `104.131.94.68`. Packaging does not deploy it.
These checks exercise built HTML, not the live HTTPS endpoint or a release's
kernel qualification. See [Go's module discovery rules](https://go.dev/ref/mod#vcs-find).
