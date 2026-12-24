# Publishing

v0.3.0 is published: it was tagged on November 1, 2026 and has been in the
public Go module index since November 11, 2026 (UTC). Do not move or retag it.

To publish the documentation site, push `main` to GitHub first, because the
pages link to files there. Then:

1. `make site && bash site/deploy.sh package` builds the archive locally.
2. `bash site/deploy.sh ship site/release/ublk-ID.tar.gz` deploys it.
3. Check discovery with `GOPROXY=direct go list -m ublk.ehrlich.dev/go-ublk@v0.3.0`.
