#!/usr/bin/env bash
# Tests for sync-upstream.sh. Builds fixture repositories in a temporary directory,
# stubs gh and mimir, and checks exit codes, output, stub logs, and pushed refs.
#
# Usage: bash scripts/fleet/sync-upstream_test.sh

set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
SYNC="$SCRIPT_DIR/sync-upstream.sh"

ROOT=$(mktemp -d)
trap 'rm -r "$ROOT"' EXIT

export GIT_AUTHOR_NAME=Test GIT_AUTHOR_EMAIL=test@example.com
export GIT_COMMITTER_NAME=Test GIT_COMMITTER_EMAIL=test@example.com
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null

FAILS=0
CASES=0

pass() { echo "PASS: $1"; }
fail() { echo "FAIL: $1"; FAILS=$((FAILS + 1)); }

# expect <case> <description> <command...>: run the command as a condition.
expect() {
  local name=$1 desc=$2
  shift 2
  if "$@"; then :; else fail "$name: $desc"; CASE_OK=0; fi
}

begin() { CASES=$((CASES + 1)); CASE_OK=1; CASE_NAME=$1; }
finish() { if [ "$CASE_OK" = 1 ]; then pass "$CASE_NAME"; fi; }

contains() { grep -q -F -- "$2" "$1"; }
lacks() { ! grep -q -F -- "$2" "$1"; }
is_equal() { [ "$1" = "$2" ]; }
not_equal() { [ "$1" != "$2" ]; }

# Stub gh and mimir. They log their arguments and answer queries from env.
make_stubs() {
  local dir=$1
  mkdir -p "$dir"
  cat >"$dir/gh" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$STUB_LOG/gh.log"
if [ "$1 $2" = "pr list" ]; then
  [ -n "${STUB_GH_FAIL_LIST:-}" ] && exit 1
  # Answer only the query the script must make: open PRs against fleet.
  case " $* " in *" --base fleet "*) ;; *) exit 0 ;; esac
  case " $* " in *" --state open "*) ;; *) exit 0 ;; esac
  [ -n "${STUB_GH_HEADS:-}" ] && printf '%s\n' "$STUB_GH_HEADS"
  exit 0
fi
if [ "$1 $2" = "pr create" ]; then
  [ -n "${STUB_GH_FAIL_CREATE:-}" ] && exit 1
  while [ $# -gt 0 ]; do
    if [ "$1" = "--body-file" ]; then cp "$2" "$STUB_LOG/body.md"; fi
    shift
  done
fi
exit 0
EOF
  cat >"$dir/mimir" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$STUB_LOG/mimir.log"
if [ "$1" = "list" ]; then
  [ -n "${STUB_MIMIR_FAIL_LIST:-}" ] && exit 1
  [ -n "${STUB_MIMIR_LIST:-}" ] && echo "$STUB_MIMIR_LIST"
  exit 0
fi
if [ "$1 $2" = "create task" ]; then
  [ -n "${STUB_MIMIR_FAIL_CREATE:-}" ] && exit 1
fi
exit 0
EOF
  chmod +x "$dir/gh" "$dir/mimir"
}

# commit_file <repo> <path> <content> <message>
commit_file() {
  mkdir -p "$(dirname "$1/$2")"
  printf '%s\n' "$3" >"$1/$2"
  git -C "$1" add -A
  git -C "$1" commit -q -m "$4"
}

# make_fixture <name> <variant>: creates $ROOT/<name>/{upstream.git,origin.git,work,stubs,log}.
# Variants: uptodate, clean, conflict.
make_fixture() {
  local name=$1 variant=$2 d="$ROOT/$1" seed
  mkdir -p "$d/log" "$d/tmp"
  git init -q --bare -b main "$d/upstream.git"
  git init -q --bare -b main "$d/origin.git"
  seed="$d/seed"
  git init -q -b main "$seed"
  commit_file "$seed" internal/api/server_routes.go 'r.GET("/v1/models", h)' "initial routes"
  commit_file "$seed" shared.txt 'line one' "shared file"
  git -C "$seed" push -q "$d/upstream.git" main:main main:dev
  git -C "$seed" push -q "$d/origin.git" main:main main:dev
  # fleet carries one fork-only commit.
  git -C "$seed" checkout -q -b fleet
  if [ "$variant" = conflict ]; then
    commit_file "$seed" shared.txt 'fleet line' "fleet edit"
  else
    commit_file "$seed" fork-only.txt 'fork' "fork-only file"
  fi
  git -C "$seed" push -q "$d/origin.git" fleet:fleet
  # upstream moves on.
  git -C "$seed" checkout -q main
  case "$variant" in
    clean)
      commit_file "$seed" internal/api/server_routes.go \
        'r.GET("/v1/models", h)
r.POST("/v1/newroute", h)' "upstream adds a route"
      commit_file "$seed" sdk/api/handlers/newhandler.go 'package handlers' "upstream adds a handler"
      # Files that would run code if the job ever built or tested the tree. The filter
      # is not defined in any clone config, so it is inert; it only checks the merge copes.
      printf 'all:\n\ttouch %s/marker-make\n' "$d" >"$seed/Makefile"
      printf '#!/bin/sh\ntouch %s/marker-script\n' "$d" >"$seed/run.sh"
      chmod +x "$seed/run.sh"
      printf '* filter=plant\n' >"$seed/.gitattributes"
      git -C "$seed" add -A
      git -C "$seed" commit -q -m "upstream adds code-running files"
      ;;
    conflict)
      commit_file "$seed" shared.txt 'upstream line' "upstream edit"
      ;;
    uptodate)
      # Fleet already contains upstream main: merge it into fleet.
      git -C "$seed" checkout -q fleet
      ;;
  esac
  if [ "$variant" != uptodate ]; then
    git -C "$seed" push -q "$d/upstream.git" main:main
    # upstream dev moves too, so the dev mirror assertion can fail.
    git -C "$seed" checkout -q -b devwork
    commit_file "$seed" dev-only.txt 'dev' "upstream dev moves"
    git -C "$seed" push -q "$d/upstream.git" devwork:dev
  fi
  git clone -q "$d/origin.git" "$d/work"
  git -C "$d/work" remote add upstream "$d/upstream.git"
  make_stubs "$d/stubs"
}

# run_sync <name> [args...]: runs the script in the fixture clone. Sets RC, and writes
# $d/out and $d/err. Extra env comes from the caller's exported variables.
run_sync() {
  local name=$1 d="$ROOT/$1"
  shift
  : >"$d/log/gh.log"
  : >"$d/log/mimir.log"
  RC=0
  (
    cd "$d/work"
    TMPDIR="$d/tmp" STUB_LOG="$d/log" GH_BIN="$d/stubs/gh" MIMIR_BIN="$d/stubs/mimir" \
      ORIGIN_REPO=example/fork CPA_PARENT=CPA-10 \
      bash "$SYNC" "$@" >"$d/out" 2>"$d/err"
  ) || RC=$?
}

sync_branches() { git -C "$ROOT/$1/origin.git" for-each-ref 'refs/heads/sync/*' | wc -l | tr -d ' '; }
no_leftovers() {
  [ "$(git -C "$ROOT/$1/work" worktree list | wc -l | tr -d ' ')" = 1 ] &&
    [ -z "$(ls -A "$ROOT/$1/tmp")" ]
}

ref_of() { git -C "$ROOT/$1/$2" rev-parse --verify --quiet "$3" 2>/dev/null || echo none; }

# 1. Up to date.
begin "up to date"
make_fixture c1 uptodate
# In the uptodate variant upstream main equals the initial commit, already in fleet.
run_sync c1
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "prints up to date" contains "$ROOT/c1/out" "up to date"
expect "$CASE_NAME" "no gh write" lacks "$ROOT/c1/log/gh.log" "pr create"
expect "$CASE_NAME" "no mimir create" lacks "$ROOT/c1/log/mimir.log" "create"
finish

# 2. Already pending: open PR.
begin "already pending (open PR)"
make_fixture c2 clean
STUB_GH_HEADS=$'feature/x\nsync/upstream-deadbeef' run_sync c2
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "prints already pending" contains "$ROOT/c2/out" "already pending"
expect "$CASE_NAME" "no gh create" lacks "$ROOT/c2/log/gh.log" "pr create"
expect "$CASE_NAME" "no mimir create" lacks "$ROOT/c2/log/mimir.log" "create"
expect "$CASE_NAME" "a different sha's PR counts" contains "$ROOT/c2/out" "already pending: open PR"
expect "$CASE_NAME" "queried open PRs against fleet" contains "$ROOT/c2/log/gh.log" "--base fleet"
expect "$CASE_NAME" "no push" is_equal "$(sync_branches c2)" 0
finish

# 3. Already pending: open task.
begin "already pending (open task)"
make_fixture c3 clean
STUB_MIMIR_LIST=CPA-99 run_sync c3
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "prints already pending" contains "$ROOT/c3/out" "already pending"
expect "$CASE_NAME" "no gh create" lacks "$ROOT/c3/log/gh.log" "pr create"
expect "$CASE_NAME" "names the task" contains "$ROOT/c3/out" "CPA-99"
expect "$CASE_NAME" "scoped list" contains "$ROOT/c3/log/mimir.log" "list -s CPA"
expect "$CASE_NAME" "no push" is_equal "$(sync_branches c3)" 0
finish

# 4. Conflict.
begin "conflict"
make_fixture c4 conflict
run_sync c4
expect "$CASE_NAME" "exit 2" is_equal "$RC" 2
expect "$CASE_NAME" "prints conflict" contains "$ROOT/c4/out" "conflict"
expect "$CASE_NAME" "one mimir create task" is_equal \
  "$(grep -c '^create task ' "$ROOT/c4/log/mimir.log")" 1
expect "$CASE_NAME" "task names the file" contains "$ROOT/c4/log/mimir.log" "shared.txt"
expect "$CASE_NAME" "task has the parent" contains "$ROOT/c4/log/mimir.log" "--parent CPA-10"
expect "$CASE_NAME" "no branch pushed" is_equal \
  "$(git -C "$ROOT/c4/origin.git" for-each-ref 'refs/heads/sync/*' | wc -l | tr -d ' ')" 0
expect "$CASE_NAME" "no gh create" lacks "$ROOT/c4/log/gh.log" "pr create"
expect "$CASE_NAME" "pending query is scoped" contains "$ROOT/c4/log/mimir.log" "list -s CPA"
expect "$CASE_NAME" "worktree and temp dir removed" no_leftovers c4
finish

# 5. Clean merge.
begin "clean merge"
make_fixture c5 clean
run_sync c5
usha=$(git -C "$ROOT/c5/upstream.git" rev-parse --short=8 main)
branch="sync/upstream-$usha"
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "prints opened" contains "$ROOT/c5/out" "opened"
expect "$CASE_NAME" "branch in origin" not_equal "$(ref_of c5 origin.git "refs/heads/$branch")" none
parents=$(git -C "$ROOT/c5/origin.git" rev-list --parents -n 1 "refs/heads/$branch" | wc -w | tr -d ' ')
expect "$CASE_NAME" "merge commit with two parents" is_equal "$parents" 3
expect "$CASE_NAME" "one draft PR against fleet" is_equal \
  "$(grep -c -- 'pr create .*--draft' "$ROOT/c5/log/gh.log")" 1
expect "$CASE_NAME" "base is fleet" contains "$ROOT/c5/log/gh.log" "--base fleet"
expect "$CASE_NAME" "head is the branch" contains "$ROOT/c5/log/gh.log" "--head $branch"
expect "$CASE_NAME" "body lists the new route" contains "$ROOT/c5/log/body.md" '/v1/newroute'
expect "$CASE_NAME" "body lists the new handler" contains "$ROOT/c5/log/body.md" 'sdk/api/handlers/newhandler.go'
expect "$CASE_NAME" "body says no build or tests ran" contains "$ROOT/c5/log/body.md" 'ran no build or tests'
expect "$CASE_NAME" "body tells the reviewer to run go test" contains "$ROOT/c5/log/body.md" 'go test ./...'
expect "$CASE_NAME" "body points at the flaky-test section" contains "$ROOT/c5/log/body.md" 'upstream-sync.md#known-flaky-upstream-tests'
expect "$CASE_NAME" "body names the merge-commit rule" contains "$ROOT/c5/log/body.md" 'merge commit'
expect "$CASE_NAME" "body links the checklist" contains "$ROOT/c5/log/body.md" 'docs/fleet/upstream-sync.md#audit-checklist'
expect "$CASE_NAME" "no mimir create" lacks "$ROOT/c5/log/mimir.log" "create"
expect "$CASE_NAME" "worktree removed" is_equal \
  "$(git -C "$ROOT/c5/work" worktree list | wc -l | tr -d ' ')" 1
finish

# 7. Mirrors fast-forward.
begin "mirrors fast-forward"
make_fixture c7 clean
run_sync c7
expect "$CASE_NAME" "origin main equals upstream main" is_equal \
  "$(ref_of c7 origin.git refs/heads/main)" "$(ref_of c7 upstream.git refs/heads/main)"
expect "$CASE_NAME" "origin dev equals upstream dev" is_equal \
  "$(ref_of c7 origin.git refs/heads/dev)" "$(ref_of c7 upstream.git refs/heads/dev)"
finish

# 8. Diverged mirror warns and continues.
begin "diverged mirror warns and continues"
make_fixture c8 clean
git clone -q "$ROOT/c8/origin.git" "$ROOT/c8/other"
commit_file "$ROOT/c8/other" stray.txt 'stray' "stray commit on origin main"
git -C "$ROOT/c8/other" push -q origin main
before=$(ref_of c8 origin.git refs/heads/main)
run_sync c8
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "warns" contains "$ROOT/c8/err" "warning"
expect "$CASE_NAME" "origin main untouched" is_equal "$(ref_of c8 origin.git refs/heads/main)" "$before"
expect "$CASE_NAME" "run continued to a PR" contains "$ROOT/c8/log/gh.log" "pr create"
finish

# 9. Dry run.
begin "dry run"
make_fixture c9 clean
before_main=$(ref_of c9 origin.git refs/heads/main)
run_sync c9 --dry-run
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "says dry-run" contains "$ROOT/c9/out" "dry-run"
expect "$CASE_NAME" "no branch pushed" is_equal \
  "$(git -C "$ROOT/c9/origin.git" for-each-ref 'refs/heads/sync/*' | wc -l | tr -d ' ')" 0
expect "$CASE_NAME" "mirror not pushed" is_equal "$(ref_of c9 origin.git refs/heads/main)" "$before_main"
expect "$CASE_NAME" "no gh create" lacks "$ROOT/c9/log/gh.log" "pr create"
expect "$CASE_NAME" "no mimir create" lacks "$ROOT/c9/log/mimir.log" "create"
finish

# 10. Dry run on a conflict files no task.
begin "dry run, conflict"
make_fixture c10 conflict
run_sync c10 --dry-run
expect "$CASE_NAME" "exit 2" is_equal "$RC" 2
expect "$CASE_NAME" "no mimir create" lacks "$ROOT/c10/log/mimir.log" "create"
finish

# 11. Pending because a different sha's sync PR is open (upstream moved on).
begin "pending, different sha"
make_fixture c11 clean
STUB_GH_HEADS=sync/upstream-00000000 run_sync c11
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "already pending" contains "$ROOT/c11/out" "already pending"
expect "$CASE_NAME" "no writes" is_equal "$(sync_branches c11)$(grep -c 'pr create' "$ROOT/c11/log/gh.log" || true)" 00
finish

# 12. Pending because a live conflict task exists.
begin "pending, conflict task for another sha"
make_fixture c12 conflict
STUB_MIMIR_LIST=CPA-77 run_sync c12
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "already pending" contains "$ROOT/c12/out" "already pending"
expect "$CASE_NAME" "no mimir create" lacks "$ROOT/c12/log/mimir.log" "create"
finish

# 13. gh query fails.
begin "gh query fails"
make_fixture c13 clean
STUB_GH_FAIL_LIST=1 run_sync c13
expect "$CASE_NAME" "exit 1" is_equal "$RC" 1
expect "$CASE_NAME" "names the query" contains "$ROOT/c13/err" "gh query"
expect "$CASE_NAME" "no writes" is_equal "$(sync_branches c13)$(grep -c 'pr create' "$ROOT/c13/log/gh.log" || true)" 00
finish

# 14. mimir query fails.
begin "mimir query fails"
make_fixture c14 conflict
STUB_MIMIR_FAIL_LIST=1 run_sync c14
expect "$CASE_NAME" "exit 1" is_equal "$RC" 1
expect "$CASE_NAME" "names the query" contains "$ROOT/c14/err" "mimir query"
expect "$CASE_NAME" "no create" lacks "$ROOT/c14/log/mimir.log" "create"
expect "$CASE_NAME" "no writes" is_equal "$(sync_branches c14)" 0
finish

# 15. mimir create fails on a conflict.
begin "conflict, task creation fails"
make_fixture c15 conflict
STUB_MIMIR_FAIL_CREATE=1 run_sync c15
expect "$CASE_NAME" "exit 1" is_equal "$RC" 1
expect "$CASE_NAME" "error names the task" contains "$ROOT/c15/err" "conflict task"
expect "$CASE_NAME" "worktree and temp dir removed" no_leftovers c15
finish

# 16. Leftover branch with no PR.
begin "leftover branch, no PR"
make_fixture c16 clean
usha16=$(git -C "$ROOT/c16/upstream.git" rev-parse --short=8 main)
git -C "$ROOT/c16/origin.git" branch "sync/upstream-$usha16" fleet
run_sync c16
expect "$CASE_NAME" "exit 1" is_equal "$RC" 1
expect "$CASE_NAME" "names the branch" contains "$ROOT/c16/err" "sync/upstream-$usha16"
expect "$CASE_NAME" "no PR" lacks "$ROOT/c16/log/gh.log" "pr create"
finish

# 17. Error path after the worktree exists cleans up.
begin "PR creation fails"
make_fixture c19 clean
STUB_GH_FAIL_CREATE=1 run_sync c19
expect "$CASE_NAME" "exit 1" is_equal "$RC" 1
expect "$CASE_NAME" "worktree and temp dir removed" no_leftovers c19
finish

# 18. Stale sync branches are named in a warning.
begin "stale sync branch warning"
make_fixture c22 clean
git -C "$ROOT/c22/origin.git" branch sync/upstream-11111111 fleet
git -C "$ROOT/c22/origin.git" branch sync/upstream-22222222 fleet
STUB_GH_HEADS=sync/upstream-22222222 run_sync c22
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "names the stale branch" contains "$ROOT/c22/err" "sync/upstream-11111111"
expect "$CASE_NAME" "spares the open PR's branch" lacks "$ROOT/c22/err" "sync/upstream-22222222"
finish

# 19. The job runs no repository code.
begin "no repository code runs"
make_fixture c23 clean
run_sync c23
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "PR opened" contains "$ROOT/c23/log/gh.log" "pr create"
expect "$CASE_NAME" "no make marker" test ! -e "$ROOT/c23/marker-make"
expect "$CASE_NAME" "no script marker" test ! -e "$ROOT/c23/marker-script"
finish

# 20. A stale branch left after fleet is up to date still warns.
begin "stale branch after up to date"
make_fixture c20 uptodate
git -C "$ROOT/c20/origin.git" branch sync/upstream-33333333 fleet
run_sync c20
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "prints up to date" contains "$ROOT/c20/out" "up to date"
expect "$CASE_NAME" "names the stale branch" contains "$ROOT/c20/err" "sync/upstream-33333333"
finish

# 21. While a live conflict task exists, no branch is called stale.
begin "no deletion advice during a conflict task"
make_fixture c21 conflict
git -C "$ROOT/c21/origin.git" branch sync/upstream-44444444 fleet
STUB_MIMIR_LIST=CPA-55 run_sync c21
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "already pending" contains "$ROOT/c21/out" "already pending"
expect "$CASE_NAME" "no stale warning" lacks "$ROOT/c21/err" "stale"
expect "$CASE_NAME" "no delete advice" lacks "$ROOT/c21/err" "delete"
finish

# 22. A clean merge records the upstream base inside the merge commit. No git hook runs.
begin "clean merge records the upstream base"
make_fixture c30 clean
git -C "$ROOT/c30/upstream.git" tag v1.2.3 main
mkdir -p "$ROOT/c30/work/.git/hooks"
for hook in pre-commit commit-msg post-commit post-rewrite pre-merge-commit post-merge \
  pre-push reference-transaction post-checkout; do
  printf '#!/bin/sh\ntouch %s/marker-hook\n' "$ROOT/c30" >"$ROOT/c30/work/.git/hooks/$hook"
  chmod +x "$ROOT/c30/work/.git/hooks/$hook"
done
run_sync c30
branch="sync/upstream-$(git -C "$ROOT/c30/upstream.git" rev-parse --short=8 main)"
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "prints opened" contains "$ROOT/c30/out" "opened"
expect "$CASE_NAME" "base file holds the tag" is_equal \
  "$(git -C "$ROOT/c30/origin.git" show "refs/heads/$branch:scripts/fleet/upstream-base" 2>/dev/null)" v1.2.3
parents=$(git -C "$ROOT/c30/origin.git" rev-list --parents -n 1 "refs/heads/$branch" | wc -w | tr -d ' ')
expect "$CASE_NAME" "still one merge commit with two parents" is_equal "$parents" 3
expect "$CASE_NAME" "merge parent is upstream main" is_equal \
  "$(ref_of c30 origin.git "refs/heads/$branch^2")" "$(ref_of c30 upstream.git main)"
expect "$CASE_NAME" "no hook ran" test ! -e "$ROOT/c30/marker-hook"
expect "$CASE_NAME" "PR body names the base change" contains "$ROOT/c30/log/body.md" "scripts/fleet/upstream-base"
finish

# 23. With no v* tag upstream, the run warns and opens the PR without the file.
begin "clean merge without an upstream tag"
make_fixture c31 clean
run_sync c31
branch="sync/upstream-$(git -C "$ROOT/c31/upstream.git" rev-parse --short=8 main)"
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "prints opened" contains "$ROOT/c31/out" "opened"
expect "$CASE_NAME" "warns" contains "$ROOT/c31/err" "no v* tag reaches upstream/main"
expect "$CASE_NAME" "no base file" is_equal \
  "$(ref_of c31 origin.git "refs/heads/$branch:scripts/fleet/upstream-base")" none
finish

# 24. A conflict task tells the resolver which base to record.
begin "conflict task names the upstream base"
make_fixture c32 conflict
git -C "$ROOT/c32/upstream.git" tag v2.0.0 main
run_sync c32
expect "$CASE_NAME" "exit 2" is_equal "$RC" 2
expect "$CASE_NAME" "task names the file" contains "$ROOT/c32/log/mimir.log" "scripts/fleet/upstream-base"
expect "$CASE_NAME" "task names the tag" contains "$ROOT/c32/log/mimir.log" "v2.0.0"
finish

# set_fleet_base <name> <value>: commit scripts/fleet/upstream-base on origin's fleet.
set_fleet_base() {
  local d="$ROOT/$1"
  git -C "$d/work" checkout -q -b setbase origin/fleet
  commit_file "$d/work" scripts/fleet/upstream-base "$2" "record upstream base"
  git -C "$d/work" push -q origin setbase:fleet
  git -C "$d/work" checkout -q --detach
  git -C "$d/work" fetch -q origin
}

# 25. An older recorded base is updated in the merge.
begin "older upstream base is updated"
make_fixture c33 clean
git -C "$ROOT/c33/upstream.git" tag v1.2.3 main
set_fleet_base c33 v1.0.0
run_sync c33
branch="sync/upstream-$(git -C "$ROOT/c33/upstream.git" rev-parse --short=8 main)"
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "base file updated" is_equal \
  "$(git -C "$ROOT/c33/origin.git" show "refs/heads/$branch:scripts/fleet/upstream-base" 2>/dev/null)" v1.2.3
finish

# 26. A base that is already right leaves the merge a pure merge.
begin "current upstream base leaves the merge alone"
make_fixture c34 clean
git -C "$ROOT/c34/upstream.git" tag v1.2.3 main
set_fleet_base c34 v1.2.3
run_sync c34
branch="sync/upstream-$(git -C "$ROOT/c34/upstream.git" rev-parse --short=8 main)"
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "merge does not touch the base file" is_equal \
  "$(git -C "$ROOT/c34/origin.git" diff --name-only "refs/heads/$branch^1" "refs/heads/$branch" -- scripts/fleet/upstream-base)" ""
expect "$CASE_NAME" "PR body has no base note" lacks "$ROOT/c34/log/body.md" "also sets"
finish

# 27. A dry run shows the base it would record and pushes nothing.
begin "dry run shows the upstream base"
make_fixture c35 clean
git -C "$ROOT/c35/upstream.git" tag v1.2.3 main
run_sync c35 --dry-run
expect "$CASE_NAME" "exit 0" is_equal "$RC" 0
expect "$CASE_NAME" "output names the base" contains "$ROOT/c35/out" "to \`v1.2.3\`"
expect "$CASE_NAME" "no branch pushed" is_equal "$(sync_branches c35)" 0
finish

echo
if [ "$FAILS" -gt 0 ]; then
  echo "$FAILS check(s) failed across $CASES cases"
  exit 1
fi
echo "all $CASES cases passed"
