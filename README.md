# gomedia

Go packages for managed file bytes and image thumbnails. Applications own
storage keys, HTTP endpoints, authentication, database metadata, and the
lifecycle of their references to stored files.

- `store`: local disk, root-scoped filesystem operations, byte limits, SHA-256,
  MIME sniffing, and atomic publication after validation. `PutLinked` stores
  content once under `blobs/` and hard-links keys to it (`GCBlobs` reclaims
  unlinked blobs); `CreateUpload`/`AppendUpload` run owner-scoped resumable
  chunked uploads under `.tmp/uploads` (`GCUploads` drops stale ones). Both
  directories are reserved and cannot be written as keys.
- `imaging`: pixel-budgeted image probing and decoding, JPEG/PNG thumbnails
  without embedded source metadata, and EXIF/XMP listing and stripping for
  JPEG, PNG and WebP that keeps orientation without re-encoding pixels.

Use the Go module directly or pin it in a consuming repo at `pkg/gomedia`
with a local Go module replacement:

```go
replace github.com/cyphix/gomedia => ./pkg/gomedia
```

Initialize the submodule in fresh checkouts and include it in container builds
before downloading Go dependencies. When updating the library, merge its
change and pin the resulting commit in the consuming repo.

Run `go test ./...` and `go vet ./...` from the module root.
