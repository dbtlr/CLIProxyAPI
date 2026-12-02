# Fleet build

The Fleet gateway runs a build of this fork, not an upstream release. A build is
pinned by two values: the `fleet` commit it was built from, and the sha256 of the
binary. `scripts/fleet/build.sh` turns a commit into that binary. The binary depends
only on the commit: two builds of one commit, in any clone, produce the same bytes.
Anyone can rebuild a pinned commit and check the hash.

## What the build produces

The build makes a static linux/amd64 binary with CGO off. The gateway runs with
dynamic library plugins disabled, so it does not need CGO.

| Stamp | Value | Example |
| --- | --- | --- |
| Version | `<upstream base>-fleet.g<first 8 characters of the commit>` | `8.1.11-fleet.gfc79e90e` |
| Commit | The full commit hash | `fc79e90e…` |
| Build date | The commit's date, in UTC | `2026-12-02T12:39:52Z` |

The upstream base comes from `scripts/fleet/upstream-base` in the commit. Each
[sync merge](upstream-sync.md) sets it to the upstream release the merge is based on.
The build reads no tags, so a tag created later does not change an old commit's
binary. The version is different for every commit, so an installer that checks
whether the version string changed always sees a new build. Versions have no order:
do not compare them to decide which build is newer.

The binary prints the three stamps on its first line at startup. The management API
returns them in the `X-CPA-VERSION`, `X-CPA-COMMIT`, and `X-CPA-BUILD-DATE` headers.

The version is sent upstream in `User-Agent` headers, so it keeps the semver shape
of upstream versions.

The build exports the committed tree with `git archive` and builds the export.
Uncommitted, untracked, and ignored files never reach the binary. The export ignores
global and system git config and attributes. The build ignores the user's Go
environment file and any `go.work` file.

The build uses the model catalogs committed under `internal/registry/models`. The
gateway refreshes them from the network while it runs. The embedded copies are only
a fallback.

## Build a commit

Build on a Center, not on the gateway host. The gateway host has no Go toolchain.

1. Clone the fork and check out the commit. A shallow fetch of the one commit is
   enough:

   ```sh
   git init cliproxyapi
   cd cliproxyapi
   git fetch --depth 1 https://github.com/dbtlr/CLIProxyAPI.git <commit>
   git checkout FETCH_HEAD
   ```

2. Install the Go version named in `.tool-versions`. With mise, run `mise install`.
3. Run the build:

   ```sh
   scripts/fleet/build.sh ../out
   ```

The script prints the version, the commit, and the sha256. It writes
`cli-proxy-api` and `cli-proxy-api.sha256` to the output directory.

The script builds the commit at HEAD. When the checkout has changes, it warns that
they are not built.

The script stops with an error in these cases:

- The active `go` is not the version in `.tool-versions`. The script sets
  `GOTOOLCHAIN=local`, so Go never downloads another toolchain.
- The commit has no `scripts/fleet/upstream-base`, or the file does not hold a
  release tag such as `v8.1.11`.
- The clone has a `.git/info/attributes` file, which would change the exported
  files.

## Pin a build

1. Pick a commit on `fleet` that contains every change the gateway needs.
2. Build it with the steps above.
3. Build it a second time in a separate clone, and confirm the sha256 matches.
4. Record the commit and the binary's sha256 in Fleet's service declaration for the
   gateway.

## Upgrade

1. Merge the change into `fleet`. For upstream changes, follow the
   [upstream sync policy](upstream-sync.md).
2. Pin the new `fleet` head with the steps in [Pin a build](#pin-a-build).

To roll back, put the previous commit and sha256 back in the service declaration.
