# HFSync

A Mac app to find and download Hugging Face models, back them up to another
disk, and delete them from either place. Go and React, built with Wails v3.

For Apple silicon Macs with macOS 15 or later:
**[download the latest release](https://github.com/frifox/hfsync/releases/latest/download/HFSync-arm64.zip)**,
unzip it and move HFSync to Applications.

## Release

Push a tag named after the day, and GitHub Actions builds, signs, notarizes and
publishes it (`.github/workflows/release.yml`). A second one that day is `.2`:

    git tag 2026-12-15 && git push origin 2026-12-15

Or use Run workflow in the Actions tab, where unticking "Publish" only tests
the build and signing.

## Build

    ./build.sh                  # signed dist/HFSync.app
    ./build.sh app <folder>     # the same, in that folder
    ./build.sh release <folder> # notarized app and zip; build.sh says what it needs
    ./build.sh server <folder>  # browser version for testing; run it with WAILS_SERVER_PORT=8090
    go test ./...

Needs Go, Node and Xcode. It signs with your "Developer ID Application"
certificate; set IDENTITY to use another. This build isn't notarized, so a copy
downloaded on another Mac will be blocked by Gatekeeper; releases are.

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

## License

Copyright © 2026 Denis G. HFSync is free and open source under the
[GNU Affero General Public License v3.0](LICENSE) (AGPL-3.0-only), without any warranty.
