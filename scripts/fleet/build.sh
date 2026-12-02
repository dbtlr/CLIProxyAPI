#!/usr/bin/env bash
# build.sh - build the gateway binary that Fleet pins, from the commit at HEAD.
#
# Usage: scripts/fleet/build.sh <out-dir>
#
# Run on a Center (asgard or Valhalla), in a clone of the fork at the commit to pin.
# The binary depends only on the commit and the Go version: two builds of one commit
# write the same bytes, in any clone, shallow or full.
#
# The build:
#   - exports the committed tree at HEAD (git archive) and builds the export, so
#     uncommitted, untracked, and ignored files never reach the binary. The export
#     ignores global and system git config and attributes, and the script stops when
#     the clone has its own attributes file (.git/info/attributes);
#   - uses the Go version in .tool-versions, with GOTOOLCHAIN=local so Go never
#     switches toolchains, and stops when the active go is a different version;
#   - ignores the user's go env file and any go.work (GOENV=off, GOWORK=off);
#   - is static: CGO off, linux/amd64 (GOAMD64=v1), -trimpath, -buildvcs=false. The
#     gateway runs without dynamic library plugins, so it needs no CGO;
#   - uses the model catalogs committed under internal/registry/models. The gateway
#     refreshes them itself while it runs;
#   - stamps main.Version as <upstream base>-fleet.g<8-char hash> (for example
#     8.1.11-fleet.gfc79e90e), main.Commit as the full hash, and main.BuildDate as
#     the commit's date in UTC. The upstream base comes from the committed file
#     scripts/fleet/upstream-base, which the sync job writes in each sync merge.
#
# Writes <out-dir>/cli-proxy-api and <out-dir>/cli-proxy-api.sha256, then prints the
# version, commit, and sha256. Build, pin, and upgrade steps: docs/fleet/build.md
#
# Exit codes: 0 built; 1 error.

set -euo pipefail

BASE_FILE=scripts/fleet/upstream-base

usage() {
  # Print the leading comment block, without the comment markers.
  awk 'NR == 1 { next } /^#/ { sub(/^# ?/, ""); print; next } { exit }' "$0"
}

warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

case "${1:-}" in
  -h | --help) usage; exit 0 ;;
  "") usage >&2; die "missing <out-dir>" ;;
esac
[ $# -eq 1 ] || { usage >&2; die "expected one argument, got $#"; }
# Resolve <out-dir> against the caller's directory; it is created after the checks.
case "$1" in
  /*) OUT_ARG=$1 ;;
  *) OUT_ARG="$PWD/$1" ;;
esac

ROOT=$(git rev-parse --show-toplevel 2>/dev/null) || die "not inside a git checkout"
cd "$ROOT"

if [ -n "$(git status --porcelain 2>/dev/null)" ]; then
  warn "the checkout has changes; they are not built. The build uses the commit at HEAD."
fi

commit=$(git rev-parse HEAD)
version_base=$(git show "HEAD:$BASE_FILE" 2>/dev/null | head -n 1) ||
  die "HEAD has no $BASE_FILE; build a fleet commit that has it"
# The version goes into link flags and outbound User-Agent headers, so only a plain
# release tag is accepted.
[[ "$version_base" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] ||
  die "$BASE_FILE holds '$version_base', not a release tag such as v8.1.11"
attributes=$(git rev-parse --git-path info/attributes)
[ ! -s "$attributes" ] || die "$attributes changes how files are exported; build from a clean clone"
version="${version_base#v}-fleet.g${commit:0:8}"
build_date=$(TZ=UTC git log -1 --no-show-signature --date=format-local:%Y-%m-%dT%H:%M:%SZ --format=%cd HEAD)

TMP_ROOT=$(mktemp -d)
# shellcheck disable=SC2329  # invoked by the EXIT trap
cleanup() { rm -r "$TMP_ROOT"; }
trap cleanup EXIT
SRC="$TMP_ROOT/src"
mkdir "$SRC"
GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1 \
  git -c core.autocrlf=false -c core.eol=lf -c core.attributesFile=/dev/null \
  archive --format=tar HEAD | tar -x -C "$SRC"
cd "$SRC"

want_go=$(awk '$1 == "go" { print $2 }' .tool-versions 2>/dev/null)
[ -n "$want_go" ] || die ".tool-versions names no go version"
export GOTOOLCHAIN=local GOENV=off GOWORK=off
have_go=$(go env GOVERSION 2>/dev/null) || die "go is not runnable; install go $want_go (mise reads .tool-versions)"
[ "$have_go" = "go$want_go" ] || die "go is $have_go, but .tool-versions pins go$want_go"

mkdir -p "$OUT_ARG"
OUT_DIR=$(cd "$OUT_ARG" && pwd)
binary="$OUT_DIR/cli-proxy-api"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v1 GOFLAGS=-mod=readonly GOEXPERIMENT='' GOFIPS140=off \
  go build -trimpath -buildvcs=false \
  -ldflags="-s -w -X main.Version=$version -X main.Commit=$commit -X main.BuildDate=$build_date" \
  -o "$binary" ./cmd/server

sum=$(sha256sum "$binary" | awk '{ print $1 }')
printf '%s  cli-proxy-api\n' "$sum" >"$OUT_DIR/cli-proxy-api.sha256"

printf 'version %s\ncommit  %s\nsha256  %s\n' "$version" "$commit" "$sum"
