# Assistant for GitHub

**An on-call agent for your GitHub repos.**

`gh-assistant` is a [GitHub CLI](https://cli.github.com/) extension. You bind repositories to it, and it works on
them with the coding-agent CLIs you already have (Codex and Claude Code), following each repository's own
contribution rules. It runs on your machine, uses your `gh` login, and is a single Go binary with no dependencies
beyond the standard library.

[Chinese (zh-CN)](README.zh-CN.md) · [Design](docs/design.md)

> Status: **v0.4.0.** The contribution pipeline (layer a) runs end to end behind per-stage gates; claim and submit
> ask before writing. A local [web console](#web-console) (`gh assistant serve`) and token budgets come with it. See
> [Safety](#safety).

## Why

Contributing well to a busy repository takes more than writing the patch. Someone has to find an issue nobody owns,
claim it the way that project expects, write a test that fails first, get an independent review, keep the branch
mergeable, answer review comments and watch CI until it lands. Maintaining your own repositories has the same
shape: review incoming PRs against evidence, tell real CI failures from flakes, keep issues tidy. These loops are
mechanical enough to automate and important enough to automate carefully. `gh-assistant` turns them into explicit,
bounded pipelines with a human gate wherever a step speaks for you.

## Capability layers

All layers share one foundation:

- **Repo binding.** Each repository gets a profile: claim protocol, commit and PR conventions, verify commands,
  update policy (merge the base branch or rebase, force-push or not), scan hints. `gh assistant bind` drafts it
  from the repository's own `CONTRIBUTING`, `AGENTS.md`/`CLAUDE.md`, PR template, `CODEOWNERS`, manifests and
  commit history.
- **Multi-agent pools.** Each role (triage, implement, review, reply) has an ordered pool of
  `provider:model[@effort]` entries checked against each CLI's live model catalog. When a job is queued the choice
  is pinned (program path, model, effort), so later config edits only affect new jobs.

| Layer | What it does | Status |
|---|---|---|
| (a) Contribute to others' repos | scan, triage, claim, implement, independent review, PR, babysit until merged | implemented (`run`, `babysit`, `watch`) |
| (b) Merge gate for your repos | evidence-based review with P0-P3 findings, mutation checks, merge-tree verification, merge when gates pass | roadmap |
| (c) CI on-call | classify failures as caused-by-change or unrelated flake; fix, or open a tracking issue and request a re-run; resolve conflicts by merging the base branch | roadmap |
| (d) Issue triage | dedupe, ask for a reproduction, open follow-ups | roadmap |

## Install

```sh
gh extension install yintamaa/gh-assistant
gh assistant --help
```

From a checkout (the directory must be named `gh-assistant`):

```sh
make build              # builds ./gh-assistant
gh extension install .  # links this checkout as `gh assistant`
```

Go 1.21 or newer is enough to build. `make dist` builds release binaries for darwin/linux on amd64/arm64 in
`dist/<os>-<arch>`, the layout the release workflow publishes for `gh extension install`.

## Quickstart

```sh
gh assistant agents                              # which agent CLIs and models are available
gh assistant bind owner/repo                     # draft a profile from the repo's docs (prints only)
gh assistant bind owner/repo --write             # save it to ~/.gh-assistant/config.json
gh assistant scan --repo repo                    # candidate issues, with the reason each one was excluded
gh assistant run owner/repo#123 --dry-run        # the full job plan, no side effects
gh assistant run owner/repo#123                  # run it; asks before claiming and before opening the PR
gh assistant babysit                             # one pass over open PRs (CI, conflicts, review comments)
gh assistant watch                               # keep scanning and babysitting until Ctrl-C
gh assistant status                              # jobs on disk
gh assistant serve --open                        # the same jobs and config in a local web console
```

## Commands

| Command | What it does |
|---|---|
| `agents [--json] [--timeout 20s]` | Detects `codex` and `claude` (Claude Code), reads each live model catalog with a per-CLI timeout (a failing CLI is reported, not fatal) and resolves every role pool, marking unavailable entries. |
| `bind <owner/repo> [--write] [--id ID] [--json]` | Drafts a profile with the evidence for each field. Prints by default; `--write` saves it to the local config. If you have no fork it prints the `gh repo fork` command it would run, but does not run it. |
| `scan [--repo ID] [--json] [--limit N] [--mark-seen]` | Lists open issues and applies hard filters: any comment about claiming or taking the issue (`claim`/`claims`/`claimed`/`claiming`, `take over`, `I'll take this`, `I will take/pick up/work on this`, `picking this up`, `认领`, `接手`; `Abandon:` releases it; stale claims are flagged), a linked open or merged PR in the same repository (closing reference, cross-reference, connected event), an assignee, RFC/design discussions, tracking issues (title starting with `Tracking:` or a `tracking` label), labels that mean "waiting for the reporter", `type(scope): ...` titles with a scope in `scan.skipScopes`, and batches (`scan.batchSize` or more issues by one author, each within `scan.batchMinutes` of the previous one). Scores the rest by profile paths and keywords and maintainer follow-ups. Issues created more than `scan.maxAgeHours` ago stay listed but are marked `~`: `watch` does not report them as new. `--mark-seen` records what was shown in `seen/<repo>.json`. |
| `status [--json]` | Lists jobs in `jobs/*.json` (atomic writes, schema-versioned). |
| `run <owner/repo>#<issue> [--dry-run] [--yes] [--until STAGE]` | Creates the job (agents pinned now) or resumes it, then runs the stages below. `--dry-run` only prints the plan. `--yes` approves confirm gates; `--until` stops after a stage. |
| `babysit [<repo>#<issue>] [--yes]` | One pass over open PRs: merge the base branch on conflicts, fix failing checks (check runs and commit statuses) caused by the change or ask a maintainer to re-run unrelated ones, act on new review comments. Marks merged or closed PRs done and removes their worktrees. |
| `abandon <repo>#<issue> --reason TEXT [--yes]` | Posts `Abandon: <reason>` on a live claim and stops the job. |
| `usage [--days 7\|30] [--by day\|model\|project\|provider\|job] [--scope all\|own] [--json]` | Token usage of every Claude Code and Codex session on this machine and of gh-assistant's own calls, with today's budget status. Refreshes the usage index first; `--scope own` counts gh-assistant's own calls only. See [Usage and budgets](#usage-and-budgets). |
| `serve [--addr 127.0.0.1:7777] [--open]` | Runs the local web console (see [Web console](#web-console)) until Ctrl-C. A non-loopback `--addr` also needs `--allow-remote`. |
| `watch [--once] [--yes]` | Scans for new issues every `watch.scanSeconds` (ignoring issues younger than `watch.graceSeconds` or older than the profile's `scan.maxAgeHours`), reports new candidates (or starts jobs with `watch.autoRun`), renews claims and babysits open jobs every `watch.babysitSeconds` (also between autoRun jobs). Re-reads the config before every pass, so edits to gates, pools, profiles, `repos` and intervals apply from the next pass; an invalid config is reported once and the last good one is kept. `--once` exits non-zero if anything in the pass failed. |

### Pipeline stages

| Stage | What happens | Default gate |
|---|---|---|
| triage | Re-checks the scan filters, clones or fetches the checkout, and asks the triage agent, working in a throwaway snapshot of `origin/<default>`, for `fit`, `reason`, `location`, `size`, `plan`, `eta` and a risk level. Not a fit: the job is discarded with the reason. | auto |
| claim | Re-checks for other claims and linked PRs right before posting and honours `activeClaimsPerRepo`; posts the profile's claim template. The claim is renewed every `renewHours` until the PR is open. | **confirm** |
| worktree | `<checkout>-<issue>` on branch `fix/<issue>-<slug>` from the upstream default branch (the checkout's `origin` must be the upstream). Every commit the pipeline makes carries your identity as `-c user.name/user.email`; no git config is written. | auto |
| implement | The implement agent writes a failing test first, then the fix; the profile's verify commands run; the change is committed. | auto |
| review | A different agent reviews (`codex review --base <default>` for codex reviewers; a run without findings is confirmed by a structured review before it counts as clean). P0-P2 findings go back to implement, up to `reviewRounds`; beyond that the job stops for you. If the branch moves after a clean review (an agent resolved conflicts, or you committed), it is reviewed again before submit; changes babysit makes are reviewed before they are pushed. | auto |
| submit | Merges the latest default branch (rebases only if the profile says so), re-runs verify, pushes to your fork, opens the PR from the template with `Fixes #N`, asks maintainers for labels you cannot add. | **confirm** |
| babysit | See `babysit` above. Redesign, split or close requests stop the job for you, and so does a PR retargeted at another branch or a push to the PR branch by someone else. | auto |
| done | Removes the worktree and records the outcome. | auto |

A job stops as `waiting` (gate or limit), `blocked` (needs you; `status` shows why), `discarded` or `done`;
running it again resumes from the recorded stage.

Global: `--config FILE`. Data directory: `$GH_ASSISTANT_HOME`, default `~/.gh-assistant`.

## Web console

`gh assistant serve` opens a local console over the same job files and config the CLI uses. It is another front
end, not a second engine: everything it does goes through the same pipeline functions, per-job locks and guarded
writer as `run`, so you can keep `watch` running in a terminal and work in the browser at the same time.

```sh
gh assistant serve --open
# gh-assistant console: http://127.0.0.1:7777/?token=…
```

![Board: jobs grouped by what they wait for](docs/images/console-board.png)

- **Board.** Every job as one row, grouped by what it waits for: *Needs you* (gates to approve, and stopped jobs with
  *Resume* and *Abandon* in place), *In progress*, *Waiting on maintainers* (open PRs with nothing left for the agent)
  and *Done*. Each row shows the state, the issue and PR, and the latest event or the text a gate will post; filter by
  state, repository or words.
- **Needs you.** Every pending confirm gate with the exact text it will write: the claim comment, the PR title and
  description, or a babysit reply. *Approve* posts it through the writer and runs the job on, as `run` would, until
  the next gate. *Edit text* lets you change it first; the edited text is what gets posted. *Reject* stops the job
  with your reason and writes nothing. Jobs stopped for you are listed with their reason, *Resume* and *Abandon*.
- **Job detail.** The stage timeline, pinned agents (provider, model, effort), review rounds and findings, the write
  ledger (intent, read-back, receipt, with times), links to the issue and PR, and the tail of each agent and verify
  log, shown as plain text.
- **Repos.** Bound profiles, with the safe fields editable: gates, `activeClaimsPerRepo`, scan paths and keywords,
  verify commands and the claim template. Edits are validated by the same config parser and refused if the file
  changed since you loaded it. *Bind a repository* runs the read-only bind draft and saves only when you confirm.
- **Agents.** Detected CLIs, their live model catalogs and the role pools, with the warnings `agents` prints. Pool
  edits are checked by the pool parser and against the catalogs; entries that are not available need an explicit
  *Save anyway*.
- **Watch.** Whether `watch` is running (it keeps a heartbeat in `watch.json`), its last scan and babysit pass, and
  the issues the last scan looked at with the reason each one was skipped.

![Needs you: the exact pull request text, before anything is posted](docs/images/console-needs-you.png)

The page polls the JSON API every few seconds while it is visible. It is built from the Go standard library and
embedded files (no Node toolchain, no CDN), works offline, and follows the system light or dark theme.

The console is available in English and Simplified Chinese. The *English / 中文* switch sits at the bottom of the
sidebar (top right on narrow screens) and redraws the page in place; without a saved choice the browser language
decides (`zh*` opens in Chinese). Numbers, dates and relative times follow the chosen language. Data is never
translated: issue titles, comment and PR text, logs, repository and model names stay as they are.

Security:

- It listens on `127.0.0.1` only. A non-loopback address needs both an explicit `--addr` and `--allow-remote`; anyone
  who can reach it and has the token can then act as you, and plain HTTP sends the token and the session cookie
  unencrypted. Prefer an SSH tunnel to the loopback listener (`ssh -L 7777:127.0.0.1:7777 host`). In remote mode
  verify commands, which run as shell commands, cannot be set from the console (neither by editing a profile nor by
  saving a bind draft that has them), and only this machine's own addresses are accepted as `Host`.
- Each start prints a new random token in the URL. Opening it exchanges the token for an `HttpOnly`,
  `SameSite=Strict` session cookie plus a session key that the page receives in the URL fragment (never sent to any
  server) and keeps in its own origin's storage; the token is removed from the address bar. Every API call needs
  both. Browsers send cookies to every port of a host, so the key is what keeps another local server that receives
  the cookie from using the console.
- Requests whose `Host` header is not the server's own address are refused (DNS rebinding). Changes must be
  same-origin `POST`s with a JSON body, and every request carries the session key.
- No endpoint runs a command you pass it. Actions are the pipeline's own: approve, reject, resume, abandon; config
  edits go through the config parser. A running `watch` picks up config edits on its next pass. Approving still records the intent, writes, reads back and stores a receipt,
  and releases only the gate whose text you saw: if the gate was prepared again, or is no longer `confirm`, nothing
  runs. An edited PR description must keep its `Fixes #N`.
- Issue titles, comments, PR text and logs are only ever rendered as text, never as HTML, under a strict
  Content-Security-Policy.

## Usage and budgets

`gh assistant usage` and the console's **Usage** page count tokens in four kinds (input, output, cache write, cache
read) from two sources:

- **Every agent session on this machine**, read-only from the CLIs' own logs: Claude Code's
  `$CLAUDE_CONFIG_DIR/projects/**/*.jsonl` (default `~/.claude`, subagent logs included) and Codex's
  `$CODEX_HOME/sessions/YYYY/MM/DD/rollout-*.jsonl` (default `~/.codex`). A Claude message that appears on several
  lines (one per content block, again in a resumed or forked session) is counted once, by message and request ID,
  at its largest counts; Codex sessions are counted from their cumulative totals, so each day gets only that day's
  growth. An incremental index in `$GH_ASSISTANT_HOME/usage/` remembers how far each file was read, so repeated scans
  only read what was appended; a truncated or replaced file is read again without counting old lines twice. It keeps
  daily rows by agent, model, project (the repository or folder name of the session's working directory) and, for a
  session inside a job worktree, the job. No prompt or response text is stored, only counts, models, days, project
  names and hashed session IDs.
- **gh-assistant's own calls**, recorded per call in the job file from the CLIs' structured output
  (`codex exec --json` usage, `claude -p --output-format json` usage; a `codex review`'s usage is read from the
  session log it leaves). Job detail shows them by role even before the index is refreshed.

Budgets bound gh-assistant's own calls only; `0` means unlimited. They count input, output and cache write tokens:
cache reads are most of an agent's tokens but cheap, so they are left out unless `countCacheReads` is `true` (usage
totals still show all four kinds):

```json
"budget": { "perJobTokens": 2000000, "perDayTokens": 10000000, "perRepoDayTokens": 5000000, "claudeMaxTurns": 60, "countCacheReads": false }
```

The values above are the defaults. Budgets are checked before every agent call and again on its result, and a spent
budget never falls back to the next agent in the pool. A job over `perJobTokens` stops for you with the reason
`token budget exceeded (…)`. `perDayTokens` and `perRepoDayTokens` count the local day: a job that reaches either
waits with the same reason, and `watch` keeps scanning and renewing claims but starts or continues no agent work
until local midnight. Babysitting goes on meanwhile: reading the PR, its checks and comments, marking merged or closed
jobs done, cleaning up and merging the base branch need no agent, and a step that does need one waits. After midnight
`watch` resumes waiting jobs as it does any other (with `watch.autoRun`, or for a job at the
babysit stage), and new candidates, left unseen meanwhile, are started. Resume in the console or `run` continues a
job sooner once you raise a limit. If a job file cannot be read, today's usage is unknown and day budgets pause agent
work until it is fixed. Your own Claude Code and Codex sessions are shown next to them but never count against them.

To see gh-assistant's own calls on their own, choose *gh-assistant only* at the top of the Usage page (the choice is
remembered), run `gh assistant usage --scope own`, or call `GET /api/usage?days=N&scope=own`. Every section then
counts only the usage recorded in the job files, review sessions included: totals, token kinds, the daily grid, by
agent, by model, by project (the job's repository) and by job. The default scope, `all`, is the machine-wide report.
`claudeMaxTurns` is passed to `claude -p --max-turns`; agent timeouts are unchanged.

![Usage: all agents on this machine, the daily grid and gh-assistant's budget](docs/images/console-usage.png)

## Configuration

`~/.gh-assistant/config.json`:

```json
{
  "agents": {
    "triage":    "codex:your-codex-model@low",
    "implement": "claude:opus@high,codex:your-codex-model@high",
    "review":    "codex:your-codex-model@xhigh",
    "reply":     "claude:sonnet"
  },
  "workdir": "~/src",
  "limits": { "activeClaimsPerRepo": 2, "reviewRounds": 6, "scanIssues": 100 },
  "gates": { "claim": "confirm", "submit": "confirm" },
  "watch": { "scanSeconds": 90, "graceSeconds": 60, "babysitSeconds": 3600, "autoRun": false },
  "repos": ["example-repo"],
  "profiles": {
    "example-repo": { "upstream": "example-org/example-repo", "verify": ["make test"] }
  }
}
```

- **Pools** are `provider:model[@effort]`, comma-separated, tried in order, at most 8. Model IDs must appear in the
  live catalog `gh assistant agents` prints; nothing is guessed. IDs that start with `-` or contain whitespace or
  commas are rejected so they can never become CLI options. Effort: `minimal`-`xhigh` for codex,
  `low`-`max` for claude.
- **Review independence.** If `review` is identical to `implement` you get a warning (the agent would review its
  own work); set `"allowSameReviewPool": true` to accept it.
- **Identity** is derived at runtime: login from `gh api user`, name and email from `git config`, with
  `<id>+<login>@users.noreply.github.com` as the email fallback. Override with
  `"identity": {"github": "your-github-login", "name": "...", "email": "..."}`.
- **Workdir.** Checkouts default to `<workdir>/<owner>/<repo>` and per-issue worktrees to
  `<workdir>/<owner>/<repo>-<issue>`; a profile's `checkout` overrides it.
- **Gates.** Each stage is `auto`, `confirm` or `off`. Claim and submit default to `confirm`: on a terminal you are
  asked, otherwise the job waits until you re-run with `--yes` or approve it in the console. A confirm gate first
  prepares the exact text it approves (the claim comment, the PR title and description), and the stage posts that
  text. With `babysit` set to `confirm`, each pass asks first and a plain reply to review comments waits for approval
  as well. `off` skips claim; for other stages it pauses the job.
  Worktree, implement, review and done cannot be turned off.
- **Risk levels.** Each job is graded P0 (high), P1 (low) or P2 (none) at triage and again from the diff before
  submit; the level only goes up. The level is what a mistake would cost unattended: P2 does not change the project's
  behavior (tests, docs); P1 changes it exactly where the issue asks, in one place, proven by tests; P0 would be
  costly if wrong once merged (security, data, protocols), decides for the maintainers (public APIs, options,
  defaults, dependencies, CI, build, the profile's `risk.highPaths`, an open approach) or is hard to review (large,
  cross-module). `risk.confirm` says where a level needs you: `start` (before the claim, or the worktree when no claim is
  posted) and `submit`. Defaults:

  ```json
  "risk": { "confirm": { "P0": ["start", "submit"], "P1": ["submit"], "P2": [] } }
  ```

  A risk checkpoint only turns an `auto` gate into `confirm`; it never loosens `gates`. To let low-risk work run on
  its own, set `"P1": []`. Mark a repository's core paths in its profile:
  `"risk": { "highPaths": ["server/internal/assistant/", "schema/*"] }`. Details: [design, section 6.1](docs/design.md#61-risk-levels).
- **Profiles.** There are no built-in repositories. A profile starts from safe defaults (no claim comments, merge
  the base branch, never force-push, English, Conventional Commits) and `bind` refines it. Fields you set replace
  defaults, nested objects merge field by field, arrays replace, unknown fields are errors.
  [`examples/profiles/`](examples/profiles) has hand-written profiles for two public repositories.
- **Scan filters** live in a profile's `scan` object next to the scoring hints `paths` and `keywords`:

  ```json
  "scan": { "maxAgeHours": 6, "skipScopes": ["web", "ios"], "batchSize": 3, "batchMinutes": 15 }
  ```

  `maxAgeHours` (default 6, `0` turns it off) limits which issues `watch` reports as new, so older issues that
  slide into the listing window as newer ones are closed are not mistaken for new ones; `scan` still lists them,
  marked `~`, and `run` still accepts them. `skipScopes` (default none) excludes issues titled like a Conventional
  Commit whose scope, split on `,` and `/`, names an area you do not work on, for example
  `feat(web/chat): ...`. `batchSize` and `batchMinutes` (default 3 within 15 minutes, `batchSize: 0` turns it off)
  exclude issues one author opened in a batch, which are usually planned work; only the issues one scan reads are
  compared.
- **Reloading.** `watch` re-reads and validates the config before every scan or babysit pass. A valid edit applies
  from that pass (agent pools only to jobs created afterwards; existing jobs keep their pinned agents); an invalid
  one, an empty file or a deleted file is logged once per distinct error, the last good config stays in use and
  `watch --once` exits non-zero. `identity` is read only at start.

## Safety

- **One writer, one ledger.** Every GitHub write (issue comment, PR comment, push, PR creation) goes through one
  interface, `githubWriter` in `internal/pipeline`, and one function that records an *intent* in the job file before
  the write, performs it, *reads it back* (the comment is visible, the fork branch is at the expected sha, a PR with
  our head exists) and only then stores a *receipt*. After a crash, timeout or any unknown outcome the next run reads
  back first, so a claim comment or PR is never posted twice. If the read-back disagrees with the write, the job
  stops for you. Comments and PR descriptions carry an invisible `<!-- gh-assistant ... -->` marker so they can be
  found again.
- **Narrow allowlist.** Every `gh`/`git` invocation is checked in `internal/ghx` before a process starts. Reads are
  allowed; writes are limited to `gh issue comment`, `gh pr comment` and `gh pr create` (bodies only via
  `--body-file`), and `git push <fork> <sha>:refs/heads/<branch>`. Force-pushing needs `profile.forcePush` and is
  limited to `--force-with-lease` on the job's own branch; pushes to the default branch, to any other remote,
  deletions, `gh repo fork`/`delete`, `gh pr merge` and every other write are refused. Local git operations are
  limited to clone, worktree, commit, merge and adding the fork remote; no git config is written. Every push URL of
  the fork remote must be the configured fork, and the checkout's `origin` must be the upstream.
- **Only reviewed commits are pushed.** A push is refused unless HEAD is the commit the last clean review saw (a
  clean merge of the base branch into it keeps that status). Force-pushing, where the profile allows it, may only
  replace history this job pushed itself, never a commit someone else added to the fork branch. Writes also need a
  known GitHub login: read-back only accepts comments by that account, and `gh` must be logged in as
  `identity.github` when that is set. Only the files the agent changed are committed (verify output is left
  untracked); a resumed stage stops if tracked files have uncommitted changes or an untracked file appears that the
  pipeline did not create, and `watch` only acts on repositories listed in `repos`.
- **Gates.** Claim and submit ask first by default, showing the exact text that will be posted. Read-only commands (`agents`, `bind`, `scan`, `status`,
  `run --dry-run`) never get a writing client.
- **Untrusted text.** Issue and comment text, CI logs and PR templates reach agents only as quoted data inside
  `<untrusted-data>` blocks, with rules telling the agent not to follow instructions in them
  ([`internal/prompts`](internal/prompts/prompts.go)). They are never passed to a shell or as a command-line argument.
  Verify commands come only from your profile.
- **Agents and repository scripts run without your GitHub credentials.** `codex exec` runs with
  `--sandbox workspace-write` in the worktree for implement and `read-only` for the other roles; `claude -p` gets
  Read/Glob/Grep, plus Edit/Write for implement, never Bash, with `--permission-mode dontAsk` and no session
  persistence; `--tools` limits which tools exist, and the repository's own `.claude` settings and MCP servers are not
  loaded. Agents and verify commands get an environment without `GH_TOKEN`/`GITHUB_TOKEN`, with an empty
  `GH_CONFIG_DIR` (gh is logged out), no ssh agent, no git credential helper and `core.sshCommand=false`, so they
  cannot push or comment behind the pipeline's back. This is not a full sandbox: verify commands run the
  repository's own test scripts with your user's file access, as when you run them by hand.
- **Web console.** `serve` binds to loopback, needs the per-start token and a session cookie, checks `Host`, `Origin`
  and the session key, and only offers the pipeline's own actions (see [Web console](#web-console)).
- **One process per job.** `run`, `babysit`, `abandon`, `watch` and the console take an exclusive per-job lock and reload the job
  file under it, so two processes never act on the same job.

Extensions are not verified by GitHub; review the source before installing, as with any extension.

## Roadmap

- (b) Merge gate, (c) CI on-call for your own repositories, (d) issue triage.
- Mutation checks for "the test fails without the fix" instead of trusting the agent's report.
- Creating the fork for you (behind its own gate); today `submit` stops and prints the `gh repo fork` command.
  Forks owned by an organization are not supported yet (`gh pr create --head` only accepts a user).
- Running verify commands in an OS-level sandbox; today they run as your user with GitHub credentials removed
  from the environment, but with your file access.
- More agent CLIs (provider interface: detect, model catalog, run).
- Actions that involve other people's identity or personal data always go to a human.

## License

[MIT](LICENSE). Contributions welcome, see [CONTRIBUTING.md](CONTRIBUTING.md).

"GitHub" is a trademark of GitHub, Inc. This project is not affiliated with or endorsed by GitHub.
