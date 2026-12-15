# Developing HFSync

Go and React, built with Wails v3.

## Release

Push a tag named after the day, and GitHub Actions builds, signs, notarizes and
publishes it (`.github/workflows/release.yml`). A second one that day is `.2`:

    git tag 2026-12-15 && git push origin 2026-12-15

Or use Run workflow in the Actions tab, where unticking "Publish" only tests
the build and signing.

## Build

    make                    # the same as: make app sign install
    make app                # dist/HFSync.app, signed for use on this Mac
    make install            # builds it, then puts it in /Applications
    make app sign           # signed with your Developer ID
    make app sign install   # the same, then installs it
    go test ./...

Needs Go, Node and Xcode. Add `DEST=<folder>` to install somewhere else, or
`IDENTITY=<name>` to sign with another certificate. Without `sign`, it uses an
Apple Development certificate, or none if you don't have one. Quit HFSync before
installing over it.

These builds aren't notarized, so a copy downloaded on another Mac will be
blocked by Gatekeeper; releases are. `build.sh` does the work, and has two more
uses:

    ./build.sh release <folder> # notarized app and zip; build.sh says what it needs
    ./build.sh server <folder>  # browser version for testing; run it with WAILS_SERVER_PORT=8090

Two more checks, described in the test files: `HFSYNC_TEST_DIR=<folder on a
disk>` runs the cache tests on that disk's file system, and
`HFSYNC_LIVE=<empty folder>` alternates with Python's huggingface_hub on one cache.

## Where things are

- Models on this Mac: `~/.cache/huggingface/hub`, unless changed in Settings. `HF_HOME` is ignored, as it may point at the backup.
- Backup: `<folder>/hub`. The folder is the root of the disk the app runs from, unless changed in Settings.
- Settings, and progress of unfinished downloads: `~/Library/Application Support/HFSync`.

Both are ordinary Hugging Face caches, so `HF_HOME=/Volumes/Models` works for any app that supports it.

## Code

- `internal/hfcache`: reads and changes caches. `store.go` follows the shared blob rules of
  huggingface_hub 2.x (`utils/_shared_blobs.py`): same layout, locks and `.refs` files.
- `internal/hub`: Hugging Face API, resumable downloads, grouping files into versions.
- `service.go`, `jobs.go`: what the interface calls, and the transfer queue.
- `frontend/src`: the interface.

## Rules it keeps

- Data other models use is never deleted. If that can't be established, it is kept.
- Nothing is downloaded or copied if the disk already has the same content, and what the other location has is copied, not downloaded.
- Every downloaded or copied file is checked against its hash before it appears in the cache.
  Copies are read back from the disk for this.
- Files another program is downloading are not deleted.
