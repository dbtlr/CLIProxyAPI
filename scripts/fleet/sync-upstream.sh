#!/usr/bin/env bash
# sync-upstream.sh - bring upstream main into the fork's fleet branch.
#
# Usage: scripts/fleet/sync-upstream.sh [--dry-run] [--help]
#
# Run from a clone of the fork that has remotes "origin" and "upstream". One run:
#   1. Fetches upstream and origin (with prune).
#   2. Fast-forwards the fork mirrors: upstream/main -> origin main and
#      upstream/dev -> origin dev. Never forces; a refusal is a warning.
#   3. Prints "up to date" and exits 0 when upstream/main is already in origin/fleet.
#   4. Prints "already pending" and exits 0 when any open PR against fleet has a head
#      branch sync/upstream-*, or any live task in the CPA project is titled
#      "fleet conflicts with upstream main ...". A failed query exits 1 before any write.
#      Exits 1 when origin already has the leftover branch sync/upstream-<sha>.
#   5. Trial-merges upstream/main into origin/fleet (merge commit) in a temporary
#      worktree that is always removed on exit.
#   6. On conflict: files a task, prints "conflict", exits 2.
#   7. On a clean merge: runs the checks (on an exported copy, stripped environment), pushes sync/upstream-<sha>, opens a draft
#      PR against fleet, prints "opened". Exits 3 instead of 0 when the checks failed.
#
# Exit codes: 0 done or nothing to do, 1 error, 2 conflict, 3 PR opened, checks failed.
#
# Environment:
#   GH_BIN          gh command (default: gh)
#   MIMIR_BIN       mimir command (default: mimir)
#   ORIGIN_REPO     owner/name of the fork on GitHub (default: dbtlr/CLIProxyAPI)
#   CPA_PARENT      parent task id for conflict tasks (default: CPA-10)
#   MIMIR_SCOPE     mimir project key for the pending query (default: key part of CPA_PARENT)
#   SYNC_CHECK_CMD  check command run on an exported copy of the merge result
#                   (default: go build ./... && go vet ./... && go test ./...)
#
# --dry-run does everything locally (fetch, trial merge, checks) but pushes nothing
# and runs no gh or mimir write command. It prints what it would do instead.
#
# Policy and the audit that follows: docs/fleet/upstream-sync.md

set -euo pipefail

GH_BIN=${GH_BIN:-gh}
MIMIR_BIN=${MIMIR_BIN:-mimir}
ORIGIN_REPO=${ORIGIN_REPO:-dbtlr/CLIProxyAPI}
CPA_PARENT=${CPA_PARENT:-CPA-10}
MIMIR_SCOPE=${MIMIR_SCOPE:-${CPA_PARENT%%-*}}
SYNC_CHECK_CMD=${SYNC_CHECK_CMD:-go build ./... && go vet ./... && go test ./...}

DRY_RUN=0

usage() {
  # Print the leading comment block, without the comment markers.
  awk 'NR == 1 { next } /^#/ { sub(/^# ?/, ""); print; next } { exit }' "$0"
}

warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
# Every git call ignores hooks, so nothing a check wrote into the clone can run with the job's credentials.
g() { git -c core.hooksPath=/dev/null "$@"; }

for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    -h | --help) usage; exit 0 ;;
    *) usage >&2; die "unknown argument: $arg" ;;
  esac
done

TMP_ROOT=""
WORKTREE=""
# shellcheck disable=SC2329  # invoked by the EXIT trap
cleanup() {
  if [ -n "$WORKTREE" ]; then
    g worktree remove --force "$WORKTREE" >/dev/null 2>&1 || true
    g worktree prune >/dev/null 2>&1 || true
  fi
  if [ -n "$TMP_ROOT" ]; then
    rm -r "$TMP_ROOT" 2>/dev/null || true
  fi
}
trap cleanup EXIT

# Push one upstream branch to the same-named branch on origin without forcing.
mirror_branch() {
  local name=$1
  if ! g rev-parse --verify --quiet "refs/remotes/upstream/$name" >/dev/null; then
    warn "upstream/$name does not exist; mirror skipped"
    return 0
  fi
  if [ "$DRY_RUN" = 1 ]; then
    echo "dry-run: would push upstream/$name to origin $name"
    return 0
  fi
  if ! g push origin "refs/remotes/upstream/$name:refs/heads/$name" >/dev/null; then
    warn "origin $name was not fast-forwarded to upstream/$name (diverged or push refused); continuing"
  fi
}

# Print the value of one Go setting: the caller's variable, else what go reports.
go_setting() {
  if [ -n "${!1:-}" ]; then
    printf '%s' "${!1}"
  elif command -v go >/dev/null 2>&1; then
    go env "$1" 2>/dev/null || true
  fi
}

# Run the check command on an exported copy of the merge result (no .git), with a
# stripped environment. The command runs upstream code before any audit. env -i keeps
# tokens and agent sockets out of its environment, and the export keeps it away from
# the clone's hooks. This is not a security boundary: the code runs as the job's user
# and can read that user's files. HOME is a temporary directory; Go, proxy, and mise
# settings pass through so the build works.
run_checks() {
  local name value src="$TMP_ROOT/src"
  local envargs=("PATH=$PATH" "HOME=$TMP_ROOT/home" "TMPDIR=$TMP_ROOT/tmp")
  mkdir -p "$TMP_ROOT/home" "$TMP_ROOT/tmp" "$src"
  g -C "$WORKTREE" archive HEAD | tar -x -C "$src" || return 1
  for name in GOPATH GOMODCACHE GOCACHE; do
    value=$(go_setting "$name")
    if [ -n "$value" ]; then envargs+=("$name=$value"); fi
  done
  for name in GOFLAGS GOTOOLCHAIN GOPROXY GONOSUMDB GOPRIVATE HTTPS_PROXY HTTP_PROXY NO_PROXY $(env | sed -n 's/^\(MISE_[A-Za-z0-9_]*\)=.*/\1/p'); do
    if [ -n "${!name:-}" ]; then envargs+=("$name=${!name}"); fi
  done
  (cd "$src" && env -i "${envargs[@]}" bash -c "$SYNC_CHECK_CMD")
}

# Warn about origin sync/upstream-* branches that are neither this run's branch nor the
# head of an open sync PR. Reads $pending_prs and $BRANCH. Deletes nothing.
warn_stale_branches() {
  local ref name stale=""
  for ref in $(g for-each-ref --format='%(refname)' 'refs/remotes/origin/sync/upstream-*'); do
    name=${ref#refs/remotes/origin/}
    if [ "$name" = "$BRANCH" ] || printf '%s\n' "$pending_prs" | grep -q -x -F -- "$name"; then
      continue
    fi
    stale="$stale $name"
  done
  if [ -n "$stale" ]; then
    warn "stale sync branch(es):$stale: delete them"
  fi
}

# Build the PR body into the file named by $1.
write_body() {
  local out=$1 routes files
  routes=$(g diff --unified=0 "$BASE..upstream/main" -- internal/api sdk 2>/dev/null |
    awk '/^\+\+\+ / { file = substr($2, 3); next }
      /^\+/ && file ~ /\.go$/ && file !~ /_test\.go$/ && /\.(GET|POST|PUT|PATCH|DELETE|Any|Handle)\(/ {
        print file ": " substr($0, 2) }')
  files=$(g diff --name-only --diff-filter=A "$BASE..upstream/main" -- sdk/api/handlers internal/api 2>/dev/null |
    grep -E '\.go$' | grep -v -E '_test\.go$' || true)
  {
    echo "Merges upstream main into fleet. Merge it with a merge commit. Do not squash or rebase."
    echo
    echo "## Range"
    echo
    echo "- Upstream range: \`$BASE_SHORT..$SHA\`"
    echo "- Upstream commits: $COMMIT_COUNT"
    echo
    echo "## Checks"
    echo
    echo "Command: \`$SYNC_CHECK_CMD\`"
    echo
    if [ "$CHECK_OK" = 1 ]; then
      echo "Result: pass"
    else
      echo "Result: fail"
      echo
      echo '```'
      failing=$(grep -E '^(--- FAIL|FAIL|panic)' "$CHECK_LOG" | head -n 60 || true)
      if [ -n "$failing" ]; then
        printf '%s\n' "$failing"
      else
        tail -n 60 "$CHECK_LOG"
      fi
      echo '```'
      echo
      echo "Rerun a failing test alone and on the upstream commit before blaming the merge."
    fi
    echo
    echo "## Routes upstream added"
    echo
    if [ -n "$routes" ]; then
      echo '```'
      printf '%s\n' "$routes"
      echo '```'
    else
      echo "none"
    fi
    echo
    echo "## New handler files"
    echo
    if [ -n "$files" ]; then
      printf '%s\n' "$files" | sed 's/^/- /'
    else
      echo "none"
    fi
    echo
    echo "## Audit"
    echo
    echo "Work through the audit checklist: docs/fleet/upstream-sync.md#audit-checklist"
  } >"$out"
}

g rev-parse --git-dir >/dev/null 2>&1 || die "not inside a git repository"

# 1. Fetch.
g fetch --prune upstream >/dev/null 2>&1 || die "git fetch upstream failed"
g fetch --prune origin >/dev/null 2>&1 || die "git fetch origin failed"

# 2. Mirrors.
mirror_branch main
mirror_branch dev

# 3. Up to date?
g rev-parse --verify --quiet refs/remotes/upstream/main >/dev/null || die "upstream/main not found"
g rev-parse --verify --quiet refs/remotes/origin/fleet >/dev/null || die "origin/fleet not found"
if g merge-base --is-ancestor upstream/main origin/fleet; then
  echo "up to date"
  exit 0
fi

# 4. Already pending?
SHA=$(g rev-parse --short=8 upstream/main)
BRANCH="sync/upstream-$SHA"
pending_prs=$("$GH_BIN" pr list --repo "$ORIGIN_REPO" --base fleet --state open \
  --json headRefName --jq '.[].headRefName') || die "gh query for open PRs against fleet failed; nothing was written"
pending_pr=$(printf '%s\n' "$pending_prs" | grep '^sync/upstream-' || true)
pending_task=$("$MIMIR_BIN" list -s "$MIMIR_SCOPE" -q "fleet conflicts with upstream main" -f ids) ||
  die "mimir query for open conflict tasks failed; nothing was written"
warn_stale_branches
if [ -n "$pending_pr" ]; then
  echo "already pending: open PR from $(printf '%s' "$pending_pr" | head -n 1)"
  exit 0
fi
if [ -n "$pending_task" ]; then
  echo "already pending: open conflict task $(printf '%s' "$pending_task" | head -n 1)"
  exit 0
fi
if g rev-parse --verify --quiet "refs/remotes/origin/$BRANCH" >/dev/null; then
  die "origin already has $BRANCH but no open PR uses it; delete the branch or open its PR"
fi

# 5. Trial merge in a temporary worktree.
BASE=$(g merge-base origin/fleet upstream/main)
BASE_SHORT=$(g rev-parse --short=8 "$BASE")
COMMIT_COUNT=$(g rev-list --count "$BASE..upstream/main")
TMP_ROOT=$(mktemp -d)
WORKTREE="$TMP_ROOT/worktree"
g worktree add --detach "$WORKTREE" origin/fleet >/dev/null 2>&1 || die "could not create the worktree"
TITLE="merge: upstream main $SHA into fleet"

if ! g -C "$WORKTREE" merge --no-ff --no-edit -m "$TITLE" upstream/main >/dev/null; then
  # 6. Conflict.
  conflicts=$(g -C "$WORKTREE" diff --name-only --diff-filter=U || true)
  g -C "$WORKTREE" merge --abort >/dev/null 2>&1 || true
  if [ -z "$conflicts" ]; then
    die "merge of upstream/main into origin/fleet failed without conflicts"
  fi
  desc="Conflicting files:
$conflicts

Upstream range: $BASE_SHORT..$SHA ($COMMIT_COUNT commits).

Next step: resolve on a branch per docs/fleet/upstream-sync.md."
  if [ "$DRY_RUN" = 1 ]; then
    echo "dry-run: would file task: fleet conflicts with upstream main $SHA (parent $CPA_PARENT)"
    printf '%s\n' "$desc"
  else
    "$MIMIR_BIN" create task "fleet conflicts with upstream main $SHA" \
      --parent "$CPA_PARENT" --desc "$desc" >/dev/null ||
      die "could not file the conflict task"
  fi
  echo "conflict"
  exit 2
fi

# 7. Clean merge: run the checks without stopping on failure.
CHECK_LOG="$TMP_ROOT/check.log"
CHECK_OK=1
if ! run_checks >"$CHECK_LOG" 2>&1; then
  CHECK_OK=0
fi

BODY="$TMP_ROOT/body.md"
write_body "$BODY"

if [ "$DRY_RUN" = 1 ]; then
  echo "dry-run: clean merge of upstream main $SHA ($BASE_SHORT..$SHA, $COMMIT_COUNT commits)"
  echo "dry-run: would push $BRANCH to origin and open a draft PR against fleet"
  if [ "$CHECK_OK" = 1 ]; then echo "dry-run: checks passed"; else echo "dry-run: checks failed"; fi
  echo "dry-run: PR body follows"
  cat "$BODY"
else
  g -C "$WORKTREE" push origin "HEAD:refs/heads/$BRANCH" >/dev/null ||
    die "could not push $BRANCH to origin"
  "$GH_BIN" pr create --repo "$ORIGIN_REPO" --base fleet --head "$BRANCH" --draft \
    --title "$TITLE" --body-file "$BODY" >/dev/null ||
    die "could not open the pull request for $BRANCH"
  echo "opened"
fi

if [ "$CHECK_OK" = 1 ]; then
  exit 0
fi
exit 3
