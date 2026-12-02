#!/usr/bin/env bash
# sync-upstream.sh - bring upstream main into the fork's fleet branch.
#
# Usage: scripts/fleet/sync-upstream.sh [--dry-run] [--help]
#
# Run from a clone of the fork that has remotes "origin" and "upstream". One run:
#   1. Fetches upstream and origin (with prune).
#   2. Fast-forwards the fork mirrors: upstream/main -> origin main and
#      upstream/dev -> origin dev. Never forces; a refusal is a warning.
#   3. Reads the pending state: open PRs against fleet and live conflict tasks. A failed
#      query exits 1 before any write.
#   4. Warns about stale origin sync/upstream-* branches (see the doc), unless a live
#      conflict task exists.
#   5. Prints "up to date" and exits 0 when upstream/main is already in origin/fleet.
#   6. Prints "already pending" and exits 0 when any open PR against fleet has a head
#      branch sync/upstream-*, or any live task in the CPA project is titled
#      "fleet conflicts with upstream main ...".
#      Exits 1 when origin already has the leftover branch sync/upstream-<sha>.
#   7. Trial-merges upstream/main into origin/fleet (merge commit) in a temporary
#      worktree that is always removed on exit.
#   8. On conflict: files a task, prints "conflict", exits 2.
#   9. On a clean merge: writes the upstream base (the nearest v* tag of upstream/main)
#      to scripts/fleet/upstream-base inside the merge commit, pushes
#      sync/upstream-<sha>, opens a draft PR against fleet, prints "opened". The fleet
#      build reads its version from that file (scripts/fleet/build.sh).
#
# The job runs no repository code: no build, test, or hook. It only runs git fetch,
# merge, and push, gh, and mimir.
#
# Exit codes: 0 up to date, already pending, or opened; 2 conflict task filed; 1 error.
#
# Environment:
#   GH_BIN          gh command (default: gh)
#   MIMIR_BIN       mimir command (default: mimir)
#   ORIGIN_REPO     owner/name of the fork on GitHub (default: dbtlr/CLIProxyAPI)
#   CPA_PARENT      parent task id for conflict tasks (default: CPA-10)
#   MIMIR_SCOPE     mimir project key for the pending query (default: key part of CPA_PARENT)
#
# --dry-run does everything locally (fetch, trial merge) but pushes nothing
# and runs no gh or mimir write command. It prints what it would do instead.
#
# Policy and the audit that follows: docs/fleet/upstream-sync.md

set -euo pipefail

GH_BIN=${GH_BIN:-gh}
MIMIR_BIN=${MIMIR_BIN:-mimir}
ORIGIN_REPO=${ORIGIN_REPO:-dbtlr/CLIProxyAPI}
CPA_PARENT=${CPA_PARENT:-CPA-10}
MIMIR_SCOPE=${MIMIR_SCOPE:-${CPA_PARENT%%-*}}

DRY_RUN=0
# Every git call runs with hooks turned off: the job runs no hook of any kind.
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=/dev/null
# The fleet build reads its upstream base version from this file.
BASE_FILE=scripts/fleet/upstream-base

usage() {
  # Print the leading comment block, without the comment markers.
  awk 'NR == 1 { next } /^#/ { sub(/^# ?/, ""); print; next } { exit }' "$0"
}

warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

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
    git worktree remove --force "$WORKTREE" >/dev/null 2>&1 || true
    git worktree prune >/dev/null 2>&1 || true
  fi
  if [ -n "$TMP_ROOT" ]; then
    rm -r "$TMP_ROOT" 2>/dev/null || true
  fi
}
trap cleanup EXIT

# Push one upstream branch to the same-named branch on origin without forcing.
mirror_branch() {
  local name=$1
  if ! git rev-parse --verify --quiet "refs/remotes/upstream/$name" >/dev/null; then
    warn "upstream/$name does not exist; mirror skipped"
    return 0
  fi
  if [ "$DRY_RUN" = 1 ]; then
    echo "dry-run: would push upstream/$name to origin $name"
    return 0
  fi
  if ! git push origin "refs/remotes/upstream/$name:refs/heads/$name" >/dev/null; then
    warn "origin $name was not fast-forwarded to upstream/$name (diverged or push refused); continuing"
  fi
}

# Warn about origin sync/upstream-* branches that are not the head of an open sync PR.
# Reads $pending_prs. Skipped while a live conflict task exists: the resolution may be
# using one of the branches. Deletes nothing.
warn_stale_branches() {
  local ref name stale=""
  if [ -n "$pending_task" ]; then
    return 0
  fi
  for ref in $(git for-each-ref --format='%(refname)' 'refs/remotes/origin/sync/upstream-*'); do
    name=${ref#refs/remotes/origin/}
    if printf '%s\n' "$pending_prs" | grep -q -x -F -- "$name"; then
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
  routes=$(git diff --unified=0 "$BASE..upstream/main" -- internal/api sdk 2>/dev/null |
    awk '/^\+\+\+ / { file = substr($2, 3); next }
      /^\+/ && file ~ /\.go$/ && file !~ /_test\.go$/ && /\.(GET|POST|PUT|PATCH|DELETE|Any|Handle)\(/ {
        print file ": " substr($0, 2) }')
  files=$(git diff --name-only --diff-filter=A "$BASE..upstream/main" -- sdk/api/handlers internal/api 2>/dev/null |
    grep -E '\.go$' | grep -v -E '_test\.go$' || true)
  {
    echo "Merges upstream main into fleet. Merge it with a merge commit. Do not squash or rebase."
    echo
    echo "## Range"
    echo
    echo "- Upstream range: \`$BASE_SHORT..$SHA\`"
    echo "- Upstream commits: $COMMIT_COUNT"
    if [ -n "$BASE_NOTE" ]; then
      echo
      printf '%s\n' "$BASE_NOTE"
    fi
    echo
    echo "## Checks"
    echo
    echo "The job ran no build or tests. Before you merge, run \`go build ./...\`, \`go vet ./...\`, and \`go test ./...\`."
    echo "If a test fails, see the known flaky tests: docs/fleet/upstream-sync.md#known-flaky-upstream-tests"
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

git rev-parse --git-dir >/dev/null 2>&1 || die "not inside a git repository"

# 1. Fetch.
git fetch --prune upstream >/dev/null 2>&1 || die "git fetch upstream failed"
git fetch --prune origin >/dev/null 2>&1 || die "git fetch origin failed"

# 2. Mirrors.
mirror_branch main
mirror_branch dev

# 3. Pending state. Every query runs before any write; a failed query stops the run.
git rev-parse --verify --quiet refs/remotes/upstream/main >/dev/null || die "upstream/main not found"
git rev-parse --verify --quiet refs/remotes/origin/fleet >/dev/null || die "origin/fleet not found"
SHA=$(git rev-parse --short=8 upstream/main)
BRANCH="sync/upstream-$SHA"
pending_prs=$("$GH_BIN" pr list --repo "$ORIGIN_REPO" --base fleet --state open \
  --json headRefName --jq '.[].headRefName') || die "gh query for open PRs against fleet failed; nothing was written"
pending_pr=$(printf '%s\n' "$pending_prs" | grep '^sync/upstream-' || true)
pending_task=$("$MIMIR_BIN" list -s "$MIMIR_SCOPE" -q "fleet conflicts with upstream main" -f ids) ||
  die "mimir query for open conflict tasks failed; nothing was written"

# 4. Stale branches, on every run that got this far.
warn_stale_branches

# 5. Up to date?
if git merge-base --is-ancestor upstream/main origin/fleet; then
  echo "up to date"
  exit 0
fi

# 6. Already pending?
if [ -n "$pending_pr" ]; then
  echo "already pending: open PR from $(printf '%s' "$pending_pr" | head -n 1)"
  exit 0
fi
if [ -n "$pending_task" ]; then
  echo "already pending: open conflict task $(printf '%s' "$pending_task" | head -n 1)"
  exit 0
fi
if git rev-parse --verify --quiet "refs/remotes/origin/$BRANCH" >/dev/null; then
  die "origin already has $BRANCH but no open PR uses it; delete the branch or open its PR"
fi

# 7. Trial merge in a temporary worktree.
UPSTREAM_BASE=$(git describe --tags --match 'v[0-9]*' --abbrev=0 upstream/main 2>/dev/null || true)
BASE=$(git merge-base origin/fleet upstream/main)
BASE_SHORT=$(git rev-parse --short=8 "$BASE")
COMMIT_COUNT=$(git rev-list --count "$BASE..upstream/main")
TMP_ROOT=$(mktemp -d)
WORKTREE="$TMP_ROOT/worktree"
git worktree add --detach "$WORKTREE" origin/fleet >/dev/null 2>&1 || die "could not create the worktree"
TITLE="merge: upstream main $SHA into fleet"

if ! git -C "$WORKTREE" merge --no-ff --no-edit --no-verify -m "$TITLE" upstream/main >/dev/null; then
  # 8. Conflict.
  conflicts=$(git -C "$WORKTREE" diff --name-only --diff-filter=U || true)
  git -C "$WORKTREE" merge --abort >/dev/null 2>&1 || true
  if [ -z "$conflicts" ]; then
    die "merge of upstream/main into origin/fleet failed without conflicts"
  fi
  desc="Conflicting files:
$conflicts

Upstream range: $BASE_SHORT..$SHA ($COMMIT_COUNT commits).

Next step: resolve on a branch per docs/fleet/upstream-sync.md. In the merge, set
$BASE_FILE to the upstream base: ${UPSTREAM_BASE:-the nearest v* tag of upstream main}."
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

# 9. Clean merge. Record the upstream base inside the merge commit, so the commit alone
# fixes the build's version. Amending keeps both parents.
BASE_NOTE=""
if [ -z "$UPSTREAM_BASE" ]; then
  warn "no v* tag reaches upstream/main; $BASE_FILE left unchanged"
elif [ "$(cat "$WORKTREE/$BASE_FILE" 2>/dev/null || true)" != "$UPSTREAM_BASE" ]; then
  mkdir -p "$(dirname "$WORKTREE/$BASE_FILE")"
  printf '%s\n' "$UPSTREAM_BASE" >"$WORKTREE/$BASE_FILE"
  git -C "$WORKTREE" add "$BASE_FILE"
  git -C "$WORKTREE" commit --amend --no-edit --no-verify -q ||
    die "could not record $BASE_FILE in the merge commit"
  BASE_NOTE="The merge commit also sets \`$BASE_FILE\` to \`$UPSTREAM_BASE\`, the nearest v* tag of upstream main. The fleet build reads its version from it."
fi

BODY="$TMP_ROOT/body.md"
write_body "$BODY"

if [ "$DRY_RUN" = 1 ]; then
  echo "dry-run: clean merge of upstream main $SHA ($BASE_SHORT..$SHA, $COMMIT_COUNT commits)"
  echo "dry-run: would push $BRANCH to origin and open a draft PR against fleet"
  echo "dry-run: PR body follows"
  cat "$BODY"
else
  git -C "$WORKTREE" push origin "HEAD:refs/heads/$BRANCH" >/dev/null ||
    die "could not push $BRANCH to origin"
  "$GH_BIN" pr create --repo "$ORIGIN_REPO" --base fleet --head "$BRANCH" --draft \
    --title "$TITLE" --body-file "$BODY" >/dev/null ||
    die "could not open the pull request for $BRANCH"
  echo "opened"
fi
