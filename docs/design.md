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
babysit until merged. Implemented in phase 2 (`run`, `babysit`, `abandon`, `watch`); section 5.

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

Each stage reads and updates the job file (`jobs/<repo>-<issue>.json`) and is safe to re-run.

1. **scan**: poll candidates with `gh`. Hard filters: any comment about claiming or taking the issue ("claim",
   "claims", "claimed", "claiming", "take over", "I'll take this", "I will take/pick up/work on this", "picking this
   up", "认领", "接手"; a later `Abandon:` from the same person releases it), a linked open or merged PR in the same
   repository (closing reference, cross-reference or connected event), an assignee, RFC/design discussions, tracking
   issues (a `Tracking:` title or a `tracking` label; one item needs its own issue first), waiting for the reporter,
   and in `watch` issues younger than the grace period (60 s by default) so a claim or PR link posted right after
   creation is seen first. The claim test is deliberately broad: a false "claimed" only skips an issue, a missed one
   duplicates someone's work. Profile filters (`scan.*`): `skipScopes` excludes `type(scope): ...` titles where any
   scope segment (split on `,` and `/`) is listed; `batchSize`/`batchMinutes` (3 within 15 minutes by default)
   exclude issues one author opened in a batch, chained by the gap between consecutive issues and compared only
   among the issues one scan reads, since a batch is usually planned work; `maxAgeHours` (6 by default) keeps `watch`
   from reporting issues older than that as new. The listing is ordered by creation, so when newer issues are
   closed, older ones slide into the window unseen; `scan` still lists them, marked old, and `run` accepts them.
   Age and batches are listing-level rules applied by `scan` and `watch`; the other filters are per issue and are
   re-applied by triage and the claim stage. The first issues of a batch can be reported before the rest of it
   exists; the grace period narrows that window. Score by profile paths and keywords, maintainer-authored
   follow-ups and size.
2. **triage** (agent, read-only): re-apply the filters, clone or fetch the checkout, and ask for structured JSON
   `{fit, reason, location, size, plan, eta, risk, riskReason}` in a throwaway detached worktree of
   `origin/<default>` (the checkout's own working tree may be stale or on the user's branch). Not a fit: the job is
   discarded with the reason. A fit gets its risk level (section 6.1).
3. **claim**: right before posting, read the issue again (no new claim, no linked PR) and check
   `activeClaimsPerRepo` against jobs that hold a live claim; then post the profile's claim template. Renew every
   `renewHours` until the PR is open (`run`, `babysit` and `watch` all check); `gh assistant abandon` posts `Abandon:`.
4. **worktree**: `<checkout>-<issue>` on `fix/<issue>-<slug>` from `origin/<default>` (the checkout's `origin` must
   be the upstream). The identity from the config, or derived from `git config` / `gh api user`, is passed as
   `-c user.name=… -c user.email=…` on every commit, merge and rebase the pipeline makes; no git config is written,
   since a linked worktree shares its config with the user's checkout. An existing directory is taken over only if
   it is a worktree of the checkout, on the job's branch, without uncommitted changes, and that is checked again
   whenever a later stage resumes.
5. **implement** (agent, writes limited to the worktree): a failing test first, then the fix; then the pipeline runs
   the profile's verify commands (from the user's config only) and commits with the agent's message. A verify
   failure goes back to the agent once with the log; after that the job blocks.
6. **review** (a different agent; agents that differ from the one that actually implemented are tried first):
   `codex review --base origin/<default>` (forced read-only) for codex reviewers, whose free-text output counts as
   clean only after a structured review by the same model (reading `git diff` itself) agrees; a structured review
   prompt for others; a diff too large for a prompt (200 KiB) is never truncated but left to a reviewer that reads the repository. Review output
   with neither findings nor an explicit "no issues" verdict counts as a failed review, not a clean one. P0–P2
   findings go back to implement; after `reviewRounds` rounds with findings the job blocks for a human. The reviewed
   commit is recorded: if the branch moves before submit (an agent resolved merge conflicts, or the user committed),
   it is reviewed again, and agent changes made during babysit are reviewed before they are pushed.
7. **submit**: merge the latest `origin/<default>` (rebase only when the profile says so and allows force-pushing),
   resolve conflicts with the implement agent, re-run verify, push to the fork, open the PR (reply agent fills the
   template; the body always contains `Fixes #N`); if labels are needed but `canAdd` is false, post one comment asking
   a maintainer. A missing fork stops the job with the `gh repo fork` command to run.
8. **babysit** (`gh assistant babysit`, and hourly in `watch`): merged or closed → done. Conflicts → merge the base
   branch, verify, push. Failing checks → if the same check failed on one of the base branch's five latest commits it
   is unrelated and a maintainer is asked to re-run it; otherwise the implement agent fixes it with the failed log.
   New comments and reviews from others → the reply agent decides `fix`, `reply`, `human` or `none`; `human` (redesign,
   split, close, anything about people) blocks the job.
9. **done**: remove the worktree (kept if it has uncommitted changes) and record the outcome.

Agent calls go through the role's pool in order; a failure or quota error moves to the next entry, and every
attempt is recorded in the job with a pointer to its log under `logs/<job>/`.

## 6. Human gates

Each stage can be `auto`, `confirm` or `off` (`gates` in the config). Defaults: claim and submit are `confirm`, the
others `auto`, until the user sets them to `auto`. A confirm gate asks on a terminal; without one the job waits until
it is re-run with `--yes` or approved in the web console (section 9).

A confirm gate is prepared before anyone is asked and saved in the job (`gate`): the rendered claim comment, the PR
title and description (the reply agent writes them before the gate, not after), or a description of the stage. The
stage then writes exactly that text, edited or not, so what is approved is what is posted. A gate prepared earlier
for the same stage is kept, with its edits, until the stage runs. With `babysit` at `confirm`, a pass asks first, and
a plain reply to review comments is prepared as its own gate and posted by a later pass once it is approved. `off` skips claim and pauses at other stages; worktree, implement, review and done cannot
be turned off. `--until <stage>` stops after a stage. Anything that involves another person's identity or personal
data always goes to a human.

### 6.1 Risk levels

Every job is graded by what a mistake would cost if it ran unattended (`internal/risk`): to the upstream project and
its users once the pull request is merged, to the maintainers who must decide and review, and to the user whose
name is on the pull request and comments. Most severe first:

| Level | Meaning | Examples |
|---|---|---|
| **P0** (high) | Any of: a mistake would be costly once merged (security, authentication, permissions, credentials; data formats and migrations; protocols and compatibility; core concurrency); it decides for the maintainers (adds, removes or changes a public API, CLI flag, configuration option or default; adds or upgrades a dependency; changes CI, release or build; changes CODEOWNERS, contribution rules or agent instructions; touches the paths the project calls its core, `risk.highPaths`; the issue leaves the approach open); it is hard to review (large, cross-module, a refactor) | `.github/workflows/*`, `go.mod`, `db/migrations/*.sql`, `internal/auth/*`, a new config option, a 600-line refactor |
| **P1** (low) | Changes the project's behavior, but exactly the problem the issue describes and reproduces: in one place, nothing beyond what the issue asks for, proven by existing or new tests, easy for a maintainer to verify; nothing P0 applies | a bug fix with a reproduction |
| **P2** (none) | Does not change the project's behavior: only tests, test data, documentation or comments. A mistake costs at most a rejected pull request, and a maintainer sees at a glance whether it is right | a flaky test, a typo in the docs |

The agent judges what paths cannot show (an API or default change, an open approach, whether a change stays within
the issue); the deterministic checks below can only raise its level.

The level is assessed twice and only ever goes up:

1. **At triage.** The triage agent grades the change it would make (`risk`, `riskReason`); when in doubt it is told
   to pick the more severe level. Deterministic signals then raise it: an issue label naming security, a
   vulnerability or CVE, a breaking change, a migration, data loss or privacy; a planned path (`location`) that is
   high risk; size `L`. A planned test-only change proves nothing yet, so it never lowers the level. An answer
   without a valid level counts as P0, and so does an issue with 30 or more labels, since the issue query reads
   only 30.
2. **Before submit, from the diff** (`git diff --numstat --no-renames --ignore-submodules=none
   origin/<default>...HEAD`, so a rename is graded on both paths and a submodule pointer always counts): only tests and docs is P2, any other file is P1 (the diff cannot tell a comment from code),
   a high-risk path or more than 400 changed lines or 15 files outside tests and docs is P0. What would be submitted
   decides, whatever the plan said: a "test-only" plan that changed the project's code is P1. The diff is graded again after submit merges the base branch
   and before it pushes, since a clean merge can carry the change into another path; if the risk line changed (a
   higher level or a new reason) and submit needs a person (by `risk.confirm` or by `gates.submit`), the gate is
   asked anew. That second grading must succeed; the one before the
   gate keeps the current level when the diff cannot be read yet (a default branch changed but not fetched).

Tests and docs are recognized by path: directories such as `test`, `tests`, `__tests__`, `testdata`, `fixtures`,
`docs`; names such as `*_test.*`, `*.test.*`, `*.spec.*`, `test_*.py`; extensions `.md`, `.rst`, `.golden`, `.snap`.
High-risk paths are CI and build files (`.github/`, `Makefile`, `Dockerfile`), dependency manifests and lockfiles,
`CODEOWNERS`, contribution rules (`CONTRIBUTING.md`), agent instruction files (`AGENTS.md`, `AGENTS.override.md`,
`CLAUDE.md`, `GEMINI.md`, `.cursorrules`),
schema files (`.sql`, `.proto`, `.graphql`), key material, path words such as `auth`, `security`, `crypto`,
`secret`, `credential`, `permission`, `migration`, `schema`, `billing`, `payment`, and the profile's
`risk.highPaths` (a glob against the path or its base name, or a directory prefix ending in `/`). A test file is
never high risk, even under `auth/` or a `risk.highPaths` directory, but a `risk.highPaths` entry outranks the
docs rule (`docs/site/src/` can be marked core); CI, build and dependency files are never tests,
whatever they are named (`.github/workflows/integration_test.yml` is CI), and neither are `CODEOWNERS`,
contribution rules or agent instruction files, though they end in `.md` or sit under `docs/`.

**Checkpoints.** A level can require a person at two checkpoints: `start`, before the job first speaks for the user
or writes code (the claim when one is posted; otherwise the worktree, unless this job's claim was actually posted),
and `submit`, before the push and the PR.
`risk.confirm` maps levels to checkpoints; the default is `{"P0": ["start", "submit"], "P1": ["submit"], "P2": []}`,
and a level left out keeps its default. A checkpoint only tightens a gate (auto becomes confirm; confirm and off are
left alone), so `gates` stay the floor and risk cannot loosen them. A job without an assessment (triaged before risk
levels existed) counts as P0 until its diff is assessed. The gate shows the level and its reasons above what it
approves. That line is part of the gate's token and follows the job: when the level or its reasons change, the line
is updated, an approval of the old one releases nothing, and text a person edited is kept. The board, job detail and `status` show the level.

Not covered yet: babysit fixes are reviewed before they are pushed but not re-graded.

## 7. Data and state

- Data directory `~/.gh-assistant/` (`$GH_ASSISTANT_HOME`): `config.json`, `jobs/<repo>-<issue>.json` (stage,
  status and reason, pinned Executions, triage verdict, claim, review findings and rounds, PR and the last babysit
  summary of its checks and review, intents, the pending gate, agent attempts, events), `seen/<repo>.json` (scan
  dedupe), `logs/<job>/` (agent and verify output), `watch.json` (written by `watch`: a heartbeat every 15 s, the
  last scan and babysit pass, the candidates of the last scan with their exclusion reasons, recent errors).
- Job files are written atomically (temp file, fsync, rename) with a schema version; files from a newer version are
  refused, not downgraded.
- A restarted process resumes from the recorded stage: no duplicate claims, no duplicate PRs.
- `watch` re-reads and validates `config.json` before every scan and every babysit pass (including those between
  autoRun jobs) and swaps it in whole: gates, pools (for jobs created afterwards), profiles, `repos`, limits and
  intervals change from that pass. One scan lists issues with the config it started with. A config that fails to
  load or validate, an empty file (an editor halfway through saving) or a file that has disappeared keeps the last
  good config; each distinct error is logged once (also to `watch.json`) until a load succeeds, and makes
  `watch --once` exit non-zero. `identity` is resolved and checked against `gh` only at start.
- Every external write records an intent first and a receipt after a read-back confirms it (section 8).
- `usage/index.json` is the token usage index (`internal/usage`): per log file the offset read, its size, modification
  time and a hash of its first bytes; the largest counts seen per Claude message (keyed by a hash of message and
  request ID) and per Codex session (its cumulative total), kept 120 days for de-duplication; and daily rows of
  tokens by provider, model, project and job. A refresh stats every log, opens only changed ones, reads only complete
  lines from where it stopped, and starts a file over when it shrank or its head changed; the de-duplication state
  keeps lines counted before from counting again. Only counts, model names, local days, project names (the base name
  of the nearest directory with a `.git` entry, or the job's upstream inside a job worktree) and hashed session IDs
  are stored. A version change rebuilds it from the logs.
- Token accounting and budgets. Each agent attempt in a job file carries the usage its CLI reported
  (`codex exec --json` turn usage or cumulative token_count, `claude -p` `modelUsage`/`usage`, a `codex review`'s
  session log, whose hash is recorded so the index does not count it twice). gh-assistant's own exec and `claude -p`
  calls leave no session log (`--ephemeral`, `--no-session-persistence`), so machine-wide totals are the index plus
  those calls. `budget.perJobTokens`, `perDayTokens` and `perRepoDayTokens` count only the job files' attempts, in
  input, output and cache write tokens (`budget.countCacheReads` adds cache reads; `Budget.Count`): the
  engine checks them before every pool entry and on every result, and a spent budget never falls back to the next
  entry: the per-job budget blocks the job for a person, a day budget makes it wait. `watch` checks the day budgets
  (cached per pass) before starting a job or running one before the babysit stage, and only renews those claims
  until local midnight, then resumes waiting jobs as usual. Babysit-stage jobs keep running; their agent steps wait at
  the engine's budget check. Unreadable job files make today's usage unknown, which pauses day-budgeted work.

## 8. Write guard

1. **One writer.** `githubWriter` (in `internal/pipeline`) is the only path for issue comments, PR comments, pushes
   and PR creation. Commands that must not write (`agents`, `bind`, `scan`, `status`, `run --dry-run`) never get one;
   the engine itself only gets a real writer when writes are enabled, otherwise a refusing one.
2. **Intent, perform, read back, receipt.** `Engine.write` first returns the receipt of a completed intent. Otherwise
   it reads back (an earlier run may have performed the write and crashed before recording it), then persists a
   pending intent, performs the write and reads back again: a comment carrying the job's hidden marker
   (`<!-- gh-assistant job=… intent=… -->`) posted by the viewer, the fork branch at the expected sha
   (`git ls-remote`), or a PR whose head is `<fork owner>:<branch>` and whose body carries the marker (in any state)
   or, without it, an open PR against the default branch. Only a confirming read-back stores the receipt.
   A failed or unknown write stays pending and is read back first next time; a write that reports success but does not
   read back is marked `mismatch` and blocks the job.
3. **Only reviewed commits leave the machine.** `push` refuses any HEAD other than the recorded reviewed commit;
   submit and babysit send moved branches back through review first. With `forcePush`, the lease is only taken over
   the sha this job pushed last; a fork branch at any other commit blocks the job. The reviewed sha is pinned before
   the reviewer starts and discarded if HEAD moves during review or verify. Writes need the viewer's login (which must
   match `identity.github` when set), and read-back only accepts that account's comments. A resumed stage refuses a
   worktree with uncommitted changes to tracked files or untracked files the pipeline did not create; commits stage
   only the paths the agent changed (`git add -A -- <paths>`), never verify output. Pushes use `--no-follow-tags`.
4. **Narrow allowlist.** The `gh`/`git` runner checks every invocation before starting a process. Reads stay allowed.
   GitHub writes are exactly `gh issue comment N --repo R --body-file F`, `gh pr comment …` (same shape),
   `gh pr create --repo --base --head owner:branch --title --body-file [--draft]` and
   `git push <fork remote> <sha|HEAD>:refs/heads/<branch>`. `--force-with-lease=refs/heads/<branch>:<sha>` on the same
   branch is allowed only with `profile.forcePush`; `--force`, `+` refspecs, deletions, `--mirror`/`--all`/`--tags`,
   other remotes and the protected default branch are refused. Local mutations are limited to clone from
   `https://github.com/`, `worktree add/remove/prune`, `config --local user.name|user.email`, `remote add <fork>`,
   `add -A`, `commit -F`, `merge --no-edit <ref>`/`--abort`, and `rebase` only with force-push allowed. Everything else
   (`gh repo fork`/`delete`, `gh pr merge`, `git reset`, `branch -D`, REST writes, GraphQL mutations) is refused.
5. **No credentials for agents and scripts.** Agent CLIs and verify commands run with an environment that drops
   `GH_TOKEN`/`GITHUB_TOKEN`, points `GH_CONFIG_DIR` at an empty directory, removes the ssh agent and git credential
   helpers and sets `core.sshCommand=false`; Claude Code is never given Bash (`--tools` limits the tools that exist)
   and does not load the repository's `.claude` settings or MCP servers. Agent answers are validated against the
   task's JSON Schema; an invalid answer moves to the next agent in the pool. This keeps them from writing to GitHub
   around the ledger; it is not a full sandbox for the repository's own test scripts.
6. **One process per job.** Every entry point takes an exclusive per-job lock (`flock`) and reloads the job file under
   it before acting.
7. **Untrusted text.** All prompts live in `internal/prompts`. Third-party text (issue, comments, reviews, CI logs, PR
   template, and agent output derived from them) is wrapped in `<untrusted-data>` blocks whose closing tag is
   neutralised inside the text, under rules that forbid following instructions found there. Comment bodies are sent
   with `--body-file`, prompts on stdin; no third-party text becomes a shell command or an argument.

## 9. Web console

`gh assistant serve` is a second front end over the same files, not a second engine. Reads come straight from the
data directory (job writes are atomic, so a read sees the old or the new file); every action calls the pipeline:
`Engine.Approve` approves one gate by its token and runs the job on as `run` would, `Engine.Reject` stops the job for
a person without writing, `Engine.Resume` runs a job without approving anything, `Engine.Abandon` is the CLI's
abandon. Each takes the job's lock, so the console, `run` and `watch` never act on one job at once; a busy job is
reported, not waited for. Config edits go through `config.Update`, which takes a cross-process lock on the config
file, applies the edit only if the file is still at the version the page loaded, validates the result with the
config parser and writes it atomically.

- **Pages.** Board (one row per job, grouped into needs you, in progress, waiting on maintainers and done; stopped
  jobs resume or abandon in place), Needs you (pending gates with their text: approve, edit then
  approve, reject; stopped jobs: resume, abandon), job detail (timeline, pinned Executions, findings, write ledger,
  log tails), Repos (gates, `activeClaimsPerRepo`, scan hints, verify commands and claim template of a profile; the
  read-only bind draft, saved on confirm), Agents (CLIs, catalogs, role pools checked by the parser and the
  catalogs), Watch (heartbeat, last scan, candidates and skip reasons), Usage (`GET /api/usage?days=N`: today, 7 and
  30 day totals with the four token kinds, a 12-week daily grid in quantile steps of the accent, per-agent and
  per-model meters, by project and by job tables, and gh-assistant's budget status; the index is rescanned at most
  every 30 s). The Board header shows today's own tokens against `perDayTokens`. The page polls the JSON API every 4 s while
  visible.
- **Board sections.** A job is in *Needs you* when it has a pending gate or is stopped for a person (the count in the
  sidebar), in *Done* when it is terminal, in *Waiting on maintainers* when it is babysitting an open PR and the last
  babysit pass finished with every check read and passed (none pending), no requested changes, GitHub calling it
  mergeable, and nothing pushed or failed since (`prSettled` in the job view); *In progress* otherwise: a PR not read
  yet, a failed pass, a fix pushed after the checks, running or failing checks, requested changes, conflicts or
  mergeability still being computed may still need the agent. The sections come from one function
  (`lane` in `assets/js/fmt.js`), so the chips, sections and counts agree. State is shown by shape as well as
  color: a ringed dot needs you, a turning arc is at work, a clock waits on others, a check is done, an alert is
  stopped. The visual language (neutral surfaces, hairline strokes, 14 px card radius, these state colors) follows
  the design system of Persona, an MIT-licensed agent app.
- **Approval binds to the text.** The page sends the gate's token (a digest of its stage, kind, text and preparation
  time). Under the job's lock the engine approves only a gate with that token; if it was prepared again meanwhile,
  nothing is approved, and the run stops before doing anything if the approved stage is not the first one it reaches
  or its gate is no longer `confirm`. Approving a drafted babysit reply posts the reply and ends the pass. Edited
  text replaces the gate's text before the stage runs; it must be non-empty, bounded, keep a PR's closing reference
  and may not contain a `gh-assistant` marker, so it cannot confuse read-back.
- **Access.** Loopback only unless `--addr` and `--allow-remote` are both given. A random token per start is
  exchanged for an `HttpOnly`, `SameSite=Strict` session cookie and a session key delivered in the redirect's URL
  fragment, which the page keeps in its origin's storage and sends as `X-GHA-Key`; every API call needs both, so a
  cookie that the browser also sends to another port on the same host is not enough. The `Host` header must
  name the server (DNS rebinding). `POST`s must be same-origin (`Origin`, or `Sec-Fetch-Site`), JSON, and carry the
  session key; other methods are refused. The cookie name carries the port, so two consoles do not
  replace each other's session (cookies are scoped to the host, not the port). With `--allow-remote`, only this
  machine's addresses are accepted as `Host`, and verify commands cannot be set from the console (profile edits or
  bind drafts that carry them); plain HTTP is not encrypted, so an SSH tunnel to a loopback listener is the
  recommended way to reach a console on another machine. A running `watch` reloads the config before each pass,
  so console edits apply from its next pass.
- **Text stays text.** The API returns JSON with HTML escaping; the page builds every element with `textContent`
  and never parses data as markup; links are only followed to `https://github.com/`; a strict
  Content-Security-Policy allows no inline script or style. Log tails are bounded (64 KiB) and stripped of terminal
  escapes. Local paths are shown relative to `~`.
- **Packaging.** Standard library only: `net/http`, `embed`, vanilla JavaScript modules and one stylesheet. No Node
  toolchain at build time and no CDN at run time.

## 10. Commands

```
gh assistant agents                       # agent CLIs, live model catalogs, resolved role pools
gh assistant bind <owner/repo> [--write]  # draft a profile from the repository's docs
gh assistant scan [--repo ID]             # candidates and exclusion reasons
gh assistant run <owner/repo>#<issue> [--dry-run] [--yes] [--until STAGE]
gh assistant babysit [<repo>#<issue>]     # one pass over open PRs
gh assistant abandon <repo>#<issue> --reason TEXT
gh assistant watch [--once]               # scan + babysit loop
gh assistant status                       # jobs
gh assistant usage [--days N] [--by KEY]  # token usage of all local agents, budgets
gh assistant serve [--addr ADDR] [--open] # local web console
```

## 11. Principles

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

## 12. Status

- **v0.1.0 (phase 1, read-only):** config, `agents`, `bind`, `scan`, `status`, `run --dry-run`; no GitHub writes.
- **v0.2.0 (phase 2):** the layer (a) pipeline of section 5 with the gates of section 6 and the write guard of
  section 8; `babysit`, `abandon`, `watch`.
- **Phase 3a (unreleased):** the web console of section 9; gates prepared with their exact text; the `watch`
  heartbeat.

Next: layers (b), (c) and (d); mutation checks instead of trusting the agent's "the test failed before the fix";
creating forks behind their own gate; more agent CLIs (provider interface: detect, model catalog, run).
