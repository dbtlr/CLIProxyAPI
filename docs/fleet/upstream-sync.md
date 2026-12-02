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
2. On a conflict, the job files a task instead. Resolve it on a branch named
   `sync/upstream-<sha>` and open the PR from that branch. Keep the conflict task
   live until that PR merges. Otherwise the next run files a new task.
3. Audit the merge against the checklist below.
4. Run the review panel on the PR.
5. Merge the PR with a merge commit. Never squash and never rebase.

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
      upstream. The check reads the routed `model`, the top-level `agent` on
      interactions, `models`, `fallbacks[].model`, and `tools[].model`, at top level
      and inside each entry of a top-level `input` array.
- [ ] WebSocket turn or steering paths that bypass the shared execute functions.
- [ ] Routes that issue a token or relay a call that the check cannot see, such as
      the `/v1/live` and `/v1/realtime` routes.
- [ ] Plugin host model functions.
- [ ] Route defaults or alias mappings that change the routed model name.
- [ ] Each finding has request-check or catalog-filter coverage, or a documented
      exclusion.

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
2. Stops when `fleet` already contains upstream `main`.
3. Stops when a sync is already pending: any open PR against `fleet` from a
   `sync/upstream-*` branch, or any live task in the CPA project whose title
   contains `fleet conflicts with upstream main`. The rule does not depend on the
   upstream commit, so an upstream that moves again does not open a second PR or
   task. A failed `gh` or `mimir` query stops the run with exit 1 before any write.
   When `origin` already has the branch `sync/upstream-<sha>` and no open PR uses
   it, the run stops with exit 1 and names the branch. Delete the branch or open
   its PR.
4. Trial-merges upstream `main` into `origin/fleet` in a temporary worktree.
5. Opens a draft PR from `sync/upstream-<sha>`, or files a task on a conflict.

| Output | Exit code | Meaning |
| --- | --- | --- |
| `up to date` | 0 | `fleet` contains upstream `main`. |
| `already pending: ...` | 0 | An open sync PR or a live conflict task exists. The text names it. |
| `opened` | 0 | The PR is open and the checks passed. |
| `opened` | 3 | The PR is open and the checks failed. |
| `conflict` | 2 | The merge conflicts. The job filed a task. |
| (error text) | 1 | The run failed, a query failed, or a leftover branch exists. Read stderr. |

A refused mirror push is not an error. The job prints a warning on stderr and
continues.

The PR body states the upstream range and commit count, the check result with the
failing lines (or the last 60 lines of the log when none match), the routes
and handler files that upstream added, and a link to the audit checklist.

Environment overrides:

| Variable | Default | Use |
| --- | --- | --- |
| `GH_BIN` | `gh` | GitHub CLI command. |
| `MIMIR_BIN` | `mimir` | Task CLI command. |
| `ORIGIN_REPO` | `dbtlr/CLIProxyAPI` | The fork, as `owner/name`. |
| `CPA_PARENT` | `CPA-10` | Parent of the conflict task. |
| `MIMIR_SCOPE` | key part of `CPA_PARENT` | Project the pending query reads. The job passes it, so the clone needs no binding. |
| `SYNC_CHECK_CMD` | `go build ./... && go vet ./... && go test ./...` | Checks run in the merge worktree. |

The check command runs upstream code before anyone audits it. The job runs it on an
exported copy of the merge result (no `.git`), with `env -i`. It passes only `PATH`,
a temporary `HOME` and `TMPDIR`, the Go settings (`GOPATH`, `GOMODCACHE`, `GOCACHE`,
`GOFLAGS`, `GOTOOLCHAIN`, `GOPROXY`, `GONOSUMDB`, `GOPRIVATE`), `HTTPS_PROXY`,
`HTTP_PROXY`, `NO_PROXY`, and the `MISE_*` variables, when set. The check sees no
`GH_TOKEN`, `GITHUB_TOKEN`, `SSH_AUTH_SOCK`, or `OP_*` variable, and it cannot write
a hook into the clone's git directory by asking git where it is. The job also runs
every git command with `core.hooksPath=/dev/null`.

This is not a security boundary. The check runs unaudited upstream code as the job's
user. Any credential that user can read is exposed: files, the keychain, and config
under its home directory, such as the `gh` config. The same code can write
`~/.gitconfig`. Host requirements:

- Run the job as a dedicated user. Its only credentials are a token limited to
  pushing branches and opening PRs on the fork, and `mimir` access to the CPA board.
  Or run the check in a sandbox.
- The check environment drops `HOME`, `XDG_*`, `GOENV`, and proxy settings. Select
  Go with `MISE_GO_VERSION` (or a Go on `PATH`), and pass any proxy as `GOPROXY`,
  `HTTPS_PROXY`, `HTTP_PROXY`, or `NO_PROXY` in the job's environment. When Go comes
  from mise, also set `MISE_TRUSTED_CONFIG_PATHS` to the mise config directory: the
  check's temporary home hides mise's trust record, and mise refuses an untrusted
  config.

After the fetch, the job warns on stderr about `origin` branches named
`sync/upstream-*` that are neither the current run's branch nor the head of an open
sync PR. It deletes nothing. Delete them.

`--dry-run` fetches, trial-merges, and runs the checks. It pushes nothing and runs
no write command for gh or mimir. It prints what it would do.

Test the script with `bash scripts/fleet/sync-upstream_test.sh`. The test builds
fixture repositories and stub `gh` and `mimir` commands.

## Related

[Access profiles](access-profiles.md) describe the contract that the audit checks.
