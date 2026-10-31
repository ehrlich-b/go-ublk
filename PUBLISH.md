# Publishing v0.3.0

1. Apply the ublk.ehrlich.dev nginx change for vanity discovery.
2. Ship the packaged site archive with `site/deploy.sh ship`.
3. Press the desk publish button to publish main and tag v0.3.0.
4. Verify discovery with `GOPROXY=direct go list -m ublk.ehrlich.dev/go-ublk@v0.3.0`.
