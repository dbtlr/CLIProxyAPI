# Upstream sync policy

This fork follows `router-for-me/CLIProxyAPI`. This page states how upstream
changes reach `fleet`, the audit each one gets, and the job that starts the work.

## What the fork tracks

- `fleet` is the long-lived branch that holds the fork's own work. It tracks
  upstream `main`.
- The fork's `main` and `dev` branches mirror upstream `main` and `dev`. They carry
  no fork-only commits. The job fast-forwards them and never forces a push.
- Fork-only code lives in fork-only files where possible. Each edit to an upstream
  file is a future merge conflict.

## How a sync lands

1. A draft PR from `sync/upstream-<sha>` into `fleet` arrives from the job. Or a
   person creates the branch by hand and merges upstream `main` into it.
2. On a conflict, the job files a task instead. Resolve it on a branch, then open
   the PR from that branch.
3. Audit the merge against the checklist below.
4. Run the review panel on the PR.
5. Merge the PR with a merge commit. Never squash and never rebase.

A merge commit keeps the upstream commits in `fleet` history. Git then knows they
are merged, and the next sync does not replay them. A squash or rebase rewrites
those commits. The next sync then conflicts on changes that are already present.

## Audit checklist

Check each item against the contract in
[`internal/accessprofile/doc.go`](../../internal/accessprofile/doc.go). For each
finding, add request-check or catalog-filter coverage, or write down an exclusion.

- [ ] New routes: every route upstream added that a client key can reach.
- [ ] New execute, stream, or count paths, and new early returns, in
      `sdk/api/handlers`.
- [ ] New model lists, model detail endpoints, and model references in catalogs.
- [ ] Executor-side model substitution or fallback that can reach a model outside
      the caller's profile.
- [ ] Each finding has request-check or catalog-filter coverage, or a documented
      exclusion.

The job lists the routes and handler files that upstream added in the PR body.
The list is a starting point. It does not replace the audit.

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
2. Stops when `fleet` already contains upstream `main`.
3. Stops when a PR or task for the same upstream commit is already open.
4. Trial-merges upstream `main` into `origin/fleet` in a temporary worktree.
5. Opens a draft PR from `sync/upstream-<sha>`, or files a task on a conflict.

| Output | Exit code | Meaning |
| --- | --- | --- |
| `up to date` | 0 | `fleet` contains upstream `main`. |
| `already pending` | 0 | An open PR or task exists for this upstream commit. |
| `opened` | 0 | The PR is open and the checks passed. |
| `opened` | 3 | The PR is open and the checks failed. |
| `conflict` | 2 | The merge conflicts. The job filed a task. |
| (error text) | 1 | The run failed. Read the message on stderr. |

The PR body states the upstream range and commit count, the check result with the
failing lines, the routes and handler files that upstream added, and the audit
checklist.

Environment overrides:

| Variable | Default | Use |
| --- | --- | --- |
| `GIT_BIN` | `git` | Git command. |
| `GH_BIN` | `gh` | GitHub CLI command. |
| `MIMIR_BIN` | `mimir` | Task CLI command. |
| `ORIGIN_REPO` | `dbtlr/CLIProxyAPI` | The fork, as `owner/name`. |
| `CPA_PARENT` | `CPA-10` | Parent of the conflict task. |
| `SYNC_CHECK_CMD` | `go build ./... && go vet ./... && go test ./...` | Checks run in the merge worktree. |

`--dry-run` fetches, trial-merges, and runs the checks. It pushes nothing and runs
no write command for gh or mimir. It prints what it would do.

Test the script with `bash scripts/fleet/sync-upstream_test.sh`. The test builds
fixture repositories and stub `gh` and `mimir` commands.

## Related

[Access profiles](access-profiles.md) describe the contract that the audit checks.
