# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added

- Risk levels: each job is graded by what a mistake would cost unattended, to the upstream project, its maintainers
  and the contributor: P2 (none) does not change the project's behavior; P1 (low) changes it exactly where the issue
  asks; P0 (high) is costly if wrong once merged, decides for the maintainers, or is hard to review. The triage agent
  grades the change it plans (`risk`, `riskReason`); issue labels, planned paths and size `L` can raise it, and
  before submit the diff raises it again (tests and docs only: P2; other files: P1; security, data, schema, CI,
  build, dependency, CODEOWNERS or agent instruction paths, the profile's new `risk.highPaths`, or a large change:
  P0). The level never goes down.
- `risk.confirm` maps levels to the checkpoints that need a person, `start` (before the claim, or the worktree when
  none is posted) and `submit`; default P0 at both, P1 at submit, P2 at neither. A checkpoint only turns an `auto`
  gate into `confirm`. Gates show the level and its reasons; the board, job detail and `status` show the level.

### Changed

- Jobs triaged before this version have no risk level and count as P0 until their diff is assessed, so with `claim`
  set to `auto` such a job now waits at its claim.

## [0.4.0] - 2026-11-29

### Added

- Console language switch: English and Simplified Chinese for every page, notice and dialog, with an
  *English / 中文* control in the sidebar (top right on narrow screens). The choice is remembered; without one the
  browser language decides. Numbers, dates and relative times use `Intl` in the chosen language; data (titles,
  comment and PR text, logs, repository and model names) is never translated.
- Usage scope: *All agents on this machine* or *gh-assistant only* at the top of the Usage page, `--scope all|own` on
  `gh assistant usage` and `GET /api/usage?scope=all|own` (400 on other values). The own scope builds every section
  (totals, token kinds, daily grid, by agent, model, project and job) from the job files' records alone, without
  reading the session logs; `all` keeps the previous response.

### Fixed

- The console's watch status no longer shows an empty time when `watch.json` has no stop time.

## [0.3.0] - 2026-11-29

### Added

- Token accounting: `gh assistant usage [--days 7|30] [--by day|model|project|provider|job] [--json]` and a console
  Usage page (today, 7 and 30 day totals by token kind, a 12-week daily grid, per-agent and per-model meters, by
  project and by job tables, budget status; `GET /api/usage?days=N`). Every Claude Code and Codex session on the
  machine is read from the CLIs' own logs (`CLAUDE_CONFIG_DIR`, `CODEX_HOME` respected) into an incremental,
  de-duplicated index under `$GH_ASSISTANT_HOME/usage/` that stores counts only, never prompt or response text.
- Each agent call in a job file records the tokens its CLI reported (`codex exec --json`, `claude -p` usage, a
  `codex review`'s session log); job detail shows them by role, and the Board header shows today's own usage.
- Budgets: `budget.perJobTokens` (default 2M), `perDayTokens` (10M) and `perRepoDayTokens` (5M), counting only
  gh-assistant's own calls, checked before each agent call and on each result, never falling back to another pool
  entry. The per-job budget stops the job with `token budget exceeded (…)`; a day budget makes it wait, and `watch`
  starts no agent work until local midnight (babysitting goes on; only its agent steps wait). Budgets count input,
  output and cache write tokens; `budget.countCacheReads` adds cache reads. `budget.claudeMaxTurns` (default 60) is passed to `claude -p --max-turns`.
- `gh assistant serve [--addr 127.0.0.1:7777] [--open]`: a local web console over the same job files and config.
  Board (one row per job, grouped into needs you, in progress, waiting on maintainers and done, with the state, PR,
  checks and latest event; filters by state, repository and words), Needs you (pending gates
  with the exact text to approve, edit then approve, or reject; stopped jobs to resume or abandon), job detail
  (timeline, pinned agents, review findings, write ledger, log tails), Repos (gates, `activeClaimsPerRepo` and a
  profile's scan hints, verify commands and claim template; the read-only bind draft, saved on confirm), Agents
  (CLIs, live catalogs, role pools) and Watch (heartbeat, last scan, skip reasons). Standard library and embedded
  assets only; works offline.
- Console security: loopback only unless `--addr` and `--allow-remote` are both given; a random token per start
  exchanged for an `HttpOnly`, `SameSite=Strict` session cookie and a session key held only by the page; `Host`
  checked against DNS rebinding; `POST`s must be same-origin JSON; third-party text is rendered as text under a strict Content-Security-Policy.
  Actions use the pipeline's own functions and per-job locks, so the guarded writer stays the only way to GitHub.
- `watch` keeps a heartbeat, its last scan and babysit pass, the candidates of the last scan and recent errors in
  `watch.json`.
- Babysit records the PR state, check counts and review decision it saw.
- Profile scan filters: `scan.maxAgeHours` (default 6) keeps `watch` from reporting older issues that slide into the
  listing window as new (`scan` lists them marked `~`); `scan.skipScopes` excludes `type(scope): ...` titles with a
  listed scope segment; `scan.batchSize`/`scan.batchMinutes` (default 3 within 15 minutes) exclude issues one author
  opened in a batch.

### Changed

- A confirm gate is prepared before it is asked and stored in the job with the exact text it approves; the stage
  writes that text. The pull request title and description are now written before the submit gate (so the prompt,
  `--yes` and the console all show them) instead of after it.
- With the `babysit` gate at `confirm`, a plain reply to review comments is shown for approval before it is posted.
- Config edits (`bind --write` and the console) go through one update path that validates the result and, for the
  console, refuses to overwrite a file that changed since it was read.
- `watch` re-reads and validates the config before every pass; gates, pools, profiles, `repos` and intervals apply
  from the next pass, and an invalid config keeps the last good one with one warning per distinct error. Restarting
  `watch` after a console edit is no longer needed.
- Tracking issues (a `Tracking:` title or a `tracking` label) are excluded instead of only noted.
- Claim detection also matches "claims", "picking this up", "pick this up", "picked it up", "I will take/pick up/work
  on this", "took over", and the Chinese words for claiming and taking over.

## [0.2.0] - 2026-11-29

### Added

- `gh assistant run <owner/repo>#<issue>` drives the contribution pipeline end to end: triage, claim, worktree,
  implement, review, submit, babysit, done. Every stage resumes from the job file.
- GitHub writes (issue and PR comments, pushes to the fork, PR creation) go through a single writer. Each write is
  recorded as an intent in the job file before it is made, read back afterwards (comment visible, fork branch at the
  expected sha, PR with our head) and only then receipted. After a crash or an unknown outcome the next run reads back
  first, so claims and PRs are never duplicated. A write whose read-back disagrees stops the job.
- Per-stage gates (`auto`, `confirm`, `off`) in `gates`; claim and submit default to `confirm`. `--yes` approves
  confirm gates non-interactively; `--until <stage>` stops after a stage.
- Agent runners for `codex exec` (sandbox `workspace-write` for implement, `read-only` otherwise) and `claude -p`
  (tools limited per role), with fallback to the next pool entry on failure or quota. Reviews with a codex reviewer
  use `codex review --base <default>`; the reviewer is chosen to differ from the implementer when the pool allows it.
- All prompts and output schemas in `internal/prompts`; third-party text (issue, comments, CI logs, PR template) is
  wrapped as quoted untrusted data and never reaches a shell or a command-line argument.
- Claim handling: re-check for other claims and linked PRs right before posting, `activeClaimsPerRepo`, renewal
  every `renewHours` until the PR is open, `gh assistant abandon` posts `Abandon:`.
- `gh assistant babysit`: merge the base branch on conflicts; classify failing checks as ours or unrelated (same check
  failing on recent base commits) and fix or ask a maintainer to re-run; hand new review comments to the reply and
  implement agents; stop for a human on redesign, split or close requests.
- `gh assistant watch`: periodic scans with a grace period for new issues and hourly babysit passes;
  `watch.autoRun` starts jobs for new candidates.
- Scan: any comment mentioning claiming or taking the issue counts as a claim; merged linked PRs and closing
  references exclude an issue; new issues wait out `watch.graceSeconds`.
- Agents and verify commands run without GitHub credentials (no tokens, logged-out gh, no ssh agent or git
  credential helper); Claude Code is not given Bash and does not load the repository's `.claude` settings or MCP
  servers. Agent answers are validated against the task schema. Each job, and claiming within a repository, is
  guarded by a cross-process lock.
- Safety checks before acting: the checkout's `origin` must be the upstream, every push URL of the fork remote must
  be the configured fork, an existing worktree must be this job's, and the branch is reviewed again if it moved after
  a clean review. Commit identity is passed per command; no git config is written.
- Only the reviewed commit is ever pushed; force-pushing (where allowed) only replaces history the job pushed
  itself; writes require the GitHub login gh is actually using. Commits stage only the agent's changes, never verify
  output; pushes never carry tags. Verify commands that modify tracked files are rejected, and they run in their own
  process group that is killed on timeout.
- The `gh`/`git` allowlist gains exactly the write commands the pipeline uses; force-pushing needs
  `profile.forcePush` and is limited to `--force-with-lease` on the job's branch; protected branches, deletions and
  other remotes are refused.

### Changed

- Job files use schema version 2 (status, intents, triage, claim, findings, attempts, events). Version 1 files are
  read and upgraded on save.
- Branches are named `fix/<issue>-<slug>`.

## [0.1.0] - 2026-11-28

### Added

- Phase 1, read-only: `agents` (CLI detection, live model catalogs, role pools), `bind` (draft a profile from the
  repository's own docs), `scan` (hard filters and scoring), `status`, `run --dry-run` (job plan).
- Config at `~/.gh-assistant/config.json`, example profiles, release builds for darwin/linux amd64/arm64.
- Write guard: no GitHub writes at all.

[Unreleased]: https://github.com/yintamaa/gh-assistant/compare/v0.4.0...HEAD
[0.4.0]: https://github.com/yintamaa/gh-assistant/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/yintamaa/gh-assistant/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/yintamaa/gh-assistant/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/yintamaa/gh-assistant/releases/tag/v0.1.0
