# Design

Assistant for GitHub (`gh-assistant`) is an on-call agent you bind repositories to. It runs locally as a GitHub CLI
extension, drives the agent CLIs already installed on the machine (`codex` and `claude`) and calls `gh`
and `git` for everything that touches GitHub. It is written in Go with the standard library only.

[Chinese (zh-CN)](design.zh-CN.md)

## 1. Concepts

| Concept | Meaning |
|---|---|
| Binding / profile | One repository's rules: upstream, fork, default branch, claim protocol, commit and PR format, verify commands, update policy, label permissions, scan hints |
| Candidate | An issue found by a scan, with a score and the reasons it was excluded, if any |
| Job | One pipeline run for one issue (or PR), persisted in the data directory |
| Stage | A job's step: triage → claim → implement → review → submit → babysit → done |
| Agent pool | Ordered `provider:model[@effort],…` entries available to one role |
| Execution | The program, model and effort pinned when a job is queued; later config edits do not change it |

## 2. Capability layers

All layers share two foundations: **repo binding** (section 3) and **multi-agent pools** (section 4).

**(a) Contribute to others' repositories.** scan → triage → claim → implement → independent review → submit →
babysit until merged. Phase 1 implements the read-only parts: scan, agent resolution and the job plan.

**(b) Merge gate for your own repositories** (roadmap). An agent reviews incoming PRs and must back each finding with
evidence (file, line, reproduction), graded P0–P3. Mutation checks confirm the PR's tests fail without the change.
`git merge-tree` confirms the result merges cleanly into the current base. The PR is merged only when every gate
passes; anything else goes to a human with the evidence attached.

**(c) CI on-call** (roadmap). Each failure is classified as caused by the change or as an unrelated flake, using the
failing test, the diff and the failure history on the base branch. Caused-by-change failures are fixed in the branch.
Flakes get a tracking issue (or a comment on the existing one) and a re-run request. Conflicts are resolved by merging
the base branch.

**(d) Issue triage** (roadmap). Find duplicates, ask reporters for a reproduction when one is missing, and open
follow-up issues for work split out of reviews.

## 3. Repo binding

`gh assistant bind <owner/repo>` drafts a profile from what the repository publishes, and saves it only with `--write`:

| Field | Source |
|---|---|
| `defaultBranch` | repository settings |
| `claim` | the contributing guide or agent instructions: a `Claim:` protocol with its fields (`Plan:`, `ETA:`, `Agent:`), stale/takeover hours; a "say you are working on it" request makes claiming optional; otherwise no claim comment |
| `update`, `forcePush` | stated policy ("merge the base branch", "never force-push", "please rebase"); default merge and no force-push |
| `commit` | recent commit subjects (Conventional Commits share, language of descriptions), or the guide |
| `language` | share of Chinese characters in recent commit subjects, falling back to the README and guides |
| `prTemplate` | `.github/pull_request_template.md` and the usual alternatives |
| `verify` | commands in the guides' code blocks, else Makefile targets, `package.json` scripts (runner chosen by lockfile), `go.mod`, `Cargo.toml` |
| `fork` | the viewer's fork, if one exists; otherwise the `gh repo fork` command is printed, not run |

Every field comes with the evidence it was drawn from. A profile always starts from safe defaults: no claim comments,
merge the base branch, never force-push, English, Conventional Commits. Checkouts live at
`<workdir>/<owner>/<repo>` (default workdir `~/src`) and per-issue worktrees at `<workdir>/<owner>/<repo>-<issue>`.

There are no built-in repositories. `examples/profiles/` holds hand-written profiles for two public repositories.

## 4. Multi-agent pools

- Supported CLIs: `codex` and `claude` (Claude Code). Each provider implements the same interface: detect the
  binary, read its model catalog, run a turn; more agent CLIs can be added behind it.
- Model catalogs are read live from each CLI: codex answers app-server `model/list`; Claude Code
  answers the SDK `initialize` control request. Neither starts a model turn. If a catalog cannot be read, or a
  configured model is not in it, that entry is unavailable; nothing is guessed.
- Each role has its own pool, tried in order; on failure or exhausted quota the next entry is used:
  - `triage`: decide whether a candidate is worth doing (cheap, fast)
  - `implement`: write the code and the tests
  - `review`: independent review; must differ from `implement` in provider or at least in session
  - `reply`: draft review replies and PR descriptions
- Pool entries are validated against option injection: model IDs cannot start with `-` or contain whitespace,
  commas or control characters, and catalog entries get the same check.
- When a job is queued every role is resolved to an Execution and stored with the job.

## 5. Pipeline (layer a)

1. **scan**: poll candidates with `gh`. Hard filters: an active `Claim:`/`Take over:`, a linked open PR in the same
   repository, an assignee, RFC/design discussions, waiting for the reporter. Score by profile paths and keywords,
   maintainer-authored follow-ups and size. Open PRs in forks, merged PRs that reference the issue and checklist
   issues are reported as notes.
2. **triage** (agent): confirm on the local checkout that the problem still exists, locate the change and estimate
   its size; record why when a candidate is dropped.
3. **claim**: post the claim the profile asks for, before implementing. A checklist item gets its own issue first.
   Renew before the claim goes stale; post `Abandon:` when giving up.
4. **implement** (agent): in a dedicated worktree, write a test that reproduces the problem and fails before the fix,
   then fix it, then run the profile's verify commands.
5. **review** (a different agent): review against the base branch; confirmed findings go back to implement. Repeat
   until clean or until `reviewRounds`; past the limit, stop and hand over to a human.
6. **submit**: merge the latest base branch (no rebase, no force-push unless the profile allows it), push to the fork,
   open the PR from the template; ask maintainers for labels you cannot add.
7. **babysit**: on events and periodically, check CI, conflicts and reviews. Merge the base branch on conflicts, fix
   failures caused by the change, ask for re-runs of unrelated flakes, route review comments to implement/reply.
   Large rewrites, contradictions or requests to split or close go to a human.
8. **done**: after merge or close, remove the worktree, release the claim, record the outcome.

## 6. Human gates

Each stage can be `auto`, `confirm` or `off`. Default: scan, triage, implement and review run automatically; claim and
submit run automatically within `activeClaimsPerRepo`. Anything that involves another person's identity or personal
data always goes to a human.

## 7. Data and state

- Data directory `~/.gh-assistant/` (`$GH_ASSISTANT_HOME`): `config.json`, `jobs/<repo>-<issue>.json` (stage,
  Executions, review rounds, PR number, log pointer), `seen/<repo>.json` (scan dedupe), `logs/`.
- Job files are written atomically (temp file, fsync, rename) with a schema version; files from a newer version are
  refused, not downgraded.
- A restarted process resumes from the recorded stage: no duplicate claims, no duplicate PRs.
- Every external write records an intent first and a receipt after success. When the outcome is unknown, read back
  before deciding whether to retry.

## 8. Write guard

Phase 1 must not write to GitHub, and the code makes that structural:

1. One interface, `githubWriter`, is the only path for comments, pushes and pull requests. The phase-1
   implementation refuses every call.
2. The `gh`/`git` runner checks every invocation against a read-only allowlist before starting a process: no
   `gh issue comment`, `gh pr create`, `gh repo fork`, `git push`, REST calls with fields or non-GET methods, or
   GraphQL mutations.

Phase 2 replaces the writer with a real one behind intent/receipt records and the gates of section 6.

## 9. Commands

```
gh assistant agents                       # agent CLIs, live model catalogs, resolved role pools
gh assistant bind <owner/repo> [--write]  # draft a profile from the repository's docs
gh assistant scan [--repo ID]             # candidates and exclusion reasons
gh assistant run <repo>#<issue> --dry-run # job plan (execution is phase 2)
gh assistant status                       # jobs
gh assistant watch                        # roadmap: scan + babysit loop
```

## 10. Principles

These rules come from running the contribution loop by hand on busy open-source repositories.

- **Claim before implementing in fast-moving repositories.** Where claims expire, an unclaimed or stale issue is
  taken within hours; work done without a live claim is often wasted.
- **Failing test first.** A test that fails before the fix and passes after is the cheapest proof the change does
  what it says, and it keeps the reviewer honest too.
- **The reviewer is not the implementer.** An independent agent (different provider, or at least a fresh session)
  finds problems the author's context hides, before a maintainer has to.
- **Bounded review rounds, conservative rules.** Stop after a fixed number of rounds and hand over. When the data a
  change depends on is ambiguous, prefer the conservative rule over stacking heuristics in the consumer.
- **Merge the base branch; never force-push unless the project allows it.** Rewriting a branch under review destroys
  review context and is forbidden in many projects.
- **Ask for what you cannot do.** Labels you lack permission for and CI re-runs you cannot trigger are requested
  from maintainers, never worked around.
- **One item, one issue.** A line in a checklist issue gets its own issue before it is claimed.
- **Clean up.** Many worktrees and build caches fill disks quickly; finished jobs remove their worktree and caches.

## 11. Phase 1 status

Implemented, all read-only:

- Config with role pools, workdir, limits, identity overrides and profiles; warnings when review reuses the
  implement pool.
- `agents`, `bind` (print, or `--write` to the local config), `scan` (`--mark-seen` writes local dedupe state only),
  `status`, `run --dry-run`.
- The write guard of section 8.

Next (phase 2): triage agent calls with structured output; claims with intent/receipt and renewal; worktree
lifecycle; the implement/review loop with bounded rounds and pool fallback; submit; babysit and `watch`; the gates of
section 6. Then layers (b), (c) and (d), and more agent CLIs (provider interface: detect, model
catalog, run).
