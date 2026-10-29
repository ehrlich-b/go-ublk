The review fixture and controller bridge are copied from the independent
review of 4f676bd324053a841e15cacba08dcd0ac08e9f60. The bridge injects an
in-memory ring into the production controller; the review fixture drives
Device.Start and real queue setup with temporary files and fake queues. The
additional terminal test strengthens its public Close, Err, logging, duplicate
completion, and concurrency assertions. Run through a Go overlay: the bridge is
not included in production builds.
