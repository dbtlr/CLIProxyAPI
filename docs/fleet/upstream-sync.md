# Upstream sync policy

This fork follows `router-for-me/CLIProxyAPI`. This page states how upstream
changes reach `fleet`, the audit each one gets, and the job that starts the work.

## What the fork tracks

- `fleet` is the long-lived branch that holds the fork's own work. It tracks
  upstream `main`.
- The fork's `main` and `dev` branches mirror upstream `main` and `dev`. They carry
  no fork-only commits. The job fast-forwards them and never forces a push.
- `scripts/fleet/upstream-base` names the upstream release that `fleet` is based on:
  the nearest `v*` tag of the merged upstream `main`. Each sync merge sets it. The
  [fleet build](build.md) reads its version from this file, so a commit alone fixes
  the binary.
- Fork-only code lives in fork-only files where possible. Each edit to an upstream
  file is a future merge conflict.

## How a sync lands

1. A draft PR from `sync/upstream-<sha>` into `fleet` arrives from the job. Or a
   person creates the branch by hand and merges upstream `main` into it.
2. On a conflict, the job files a task instead. Resolve it on a branch named
   `sync/upstream-<sha>` and open the PR from that branch. In the merge commit, set
   `scripts/fleet/upstream-base` to the tag the task names. Keep the conflict task
   live until that PR merges. Otherwise the next run files a new task.
3. Audit the merge against the checklist below.
4. Run `go build ./...`, `go vet ./...`, and `go test ./...` on the PR branch. The
   job runs none of them. See [Known flaky upstream tests](#known-flaky-upstream-tests)
   before you blame the merge for a failure.
5. Run the review panel on the PR.
6. Merge the PR with a merge commit. Never squash and never rebase.

A merge commit keeps the upstream commits in `fleet` history. Git then knows they
are merged, and the next sync does not replay them. A squash or rebase rewrites
those commits. The next sync then conflicts on changes that are already present.

## Audit checklist

Read these parts of [`internal/accessprofile/doc.go`](../../internal/accessprofile/doc.go)
first: "Where the check applies", the list of request-body members the check
reads, and "Some routes call a model in a way the check cannot see". For each
finding, add request-check or catalog-filter coverage, or write down an exclusion.

- [ ] New routes that a client key can reach.
- [ ] New execute, stream, or count paths, and new early returns, in
      `sdk/api/handlers`.
- [ ] New model lists, model detail endpoints, and model references in catalogs.
- [ ] Executor-side model substitution or fallback that can reach a model outside
      the caller's profile.
- [ ] New request-body members that name a model and that the server forwards
      upstream. The check reads the routed `model` and the interactions `agent`;
      `models` (top-level array); `fallbacks[].model` (top-level array); and
      `tools[].model` in a top-level `tools` array and in a `tools` array of any
      entry of a top-level `input` array.
- [ ] WebSocket turn or steering paths that bypass the shared execute functions.
- [ ] Routes that issue a token or relay a call that the check cannot see, such as
      the `/v1/live` and `/v1/realtime` routes.
- [ ] Plugin host model functions.
- [ ] Route defaults or alias mappings that change the routed model name.
- [ ] Each finding has request-check or catalog-filter coverage, or a documented
      exclusion.
- [ ] `scripts/fleet/upstream-base` names the nearest `v*` tag of the merged upstream
      `main`: the output of `git describe --tags --match 'v[0-9]*' --abbrev=0
      upstream/main`. Use the same command when you resolve a conflict by hand.
- [ ] A change to the `go` line in `go.mod`. Set `.tool-versions` to the same
      version in the merge, so plain `go` commands keep working in a checkout.

The job lists the routes that upstream added in the PR body (every added line in a
non-test Go file under `internal/api` or `sdk` that registers a route), and the new
handler files. The PR body links to this checklist and does not repeat it. The list
is a starting point. It does not replace the audit.

## Known flaky upstream tests

Some upstream tests fail on their own. Before you blame a merge for a test
failure:

1. Rerun the failing test alone.
2. Run it on the upstream commit, without the fork's changes.

If it fails there too, the merge is not the cause. The board tracks the known
cases as seeds CPA-s3, CPA-s6, CPA-s8, CPA-s9, and CPA-s10.

## Pulling one urgent upstream commit early

Merge the commit. Do not cherry-pick it. Run `git merge <sha>` on a branch from
`fleet`, then audit and merge the PR as usual. A cherry-pick makes a new commit
that git does not link to the original, so the full sync later conflicts on it.

## The job

`scripts/fleet/sync-upstream.sh` runs once a day on a host that Fleet operates. It
runs from a clone of the fork with the remotes `origin` and `upstream`. One run:

1. Fetches both remotes and fast-forwards the mirrors.
2. Reads the pending state: any open PR against `fleet` from a `sync/upstream-*`
   branch, or any live task in the CPA project whose title contains
   `fleet conflicts with upstream main`. A failed `gh` or `mimir` query stops the run
   with exit 1 before any write.
3. Warns about stale `sync/upstream-*` branches on `origin` (see below).
4. Stops when `fleet` already contains upstream `main`.
5. Stops when a sync is already pending. The rule does not depend on the upstream
   commit, so an upstream that moves again does not open a second PR or task. When
   `origin` already has the branch `sync/upstream-<sha>` and no open PR uses it, the
   run stops with exit 1 and names the branch. Delete the branch or open its PR.
6. Trial-merges upstream `main` into `origin/fleet` in a temporary worktree.
7. On a clean merge, writes the nearest `v*` tag of upstream `main` to
   `scripts/fleet/upstream-base` inside the merge commit. It then opens a draft PR from
   `sync/upstream-<sha>`. On a conflict, it files a task that names the tag.

Every git command in the job runs with hooks turned off.

The base file changes only in a sync merge. When upstream tags a release on a commit
that `fleet` already contains, the file keeps the older tag until the next upstream
commit arrives and its sync merge updates it.

| Output | Exit code | Meaning |
| --- | --- | --- |
| `up to date` | 0 | `fleet` contains upstream `main`. |
| `already pending: ...` | 0 | An open sync PR or a live conflict task exists. The text names it. |
| `opened` | 0 | The draft PR is open. |
| `conflict` | 2 | The merge conflicts. The job filed a task. |
| (error text) | 1 | The run failed, a query failed, or a leftover branch exists. Read stderr. |

A refused mirror push is not an error. The job prints a warning on stderr and
continues.

The PR body states the upstream range and commit count, that the job ran no build or
tests and that the reviewer must run `go build ./...`, `go vet ./...`, and
`go test ./...` before merging, the routes and handler files that upstream added, and
a link to the audit checklist.

Environment overrides:

| Variable | Default | Use |
| --- | --- | --- |
| `GH_BIN` | `gh` | GitHub CLI command. |
| `MIMIR_BIN` | `mimir` | Task CLI command. |
| `ORIGIN_REPO` | `dbtlr/CLIProxyAPI` | The fork, as `owner/name`. |
| `CPA_PARENT` | `CPA-10` | Parent of the conflict task. |
| `MIMIR_SCOPE` | key part of `CPA_PARENT` | Project the pending query reads. The job passes it, so the clone needs no binding. |

The job runs no repository code: no build, no tests, no hooks, and nothing from
upstream. It runs only `git fetch`, `git merge`, and `git push`, `gh`, and `mimir`.
Upstream code is first run by the reviewer, during the audit. The job needs only a
token limited to pushing branches and opening PRs on the fork, and `mimir` access to
the CPA board. As least privilege, run it as a dedicated user that holds only those
credentials. The host needs no Go toolchain.

On every run that gets past the fetch and the pending queries, including a run that
ends at `up to date`, the job warns on stderr about `origin` branches named
`sync/upstream-*` that are not the head of an open sync PR, so a branch left after a
sync PR merged is reported. It deletes nothing. Delete them. The warning is skipped
while a live conflict task exists, because the conflict resolution may be using one
of those branches.

`--dry-run` fetches and trial-merges. It pushes nothing and runs no write command for
gh or mimir. It prints what it would do.

Test the script with `bash scripts/fleet/sync-upstream_test.sh`. The test builds
fixture repositories and stub `gh` and `mimir` commands.

## Related

[Access profiles](access-profiles.md) describe the contract that the audit checks.
