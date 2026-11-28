# Assistant for GitHub

**An on-call agent for your GitHub repos.**

`gh-assistant` is a [GitHub CLI](https://cli.github.com/) extension. You bind repositories to it, and it works on
them with the coding-agent CLIs you already have (Codex and Claude Code), following each repository's own
contribution rules. It runs on your machine, uses your `gh` login, and is a single Go binary with no dependencies
beyond the standard library.

[Chinese (zh-CN)](README.zh-CN.md) · [Design](docs/design.md)

> Status: **phase 1, read-only.** Nothing in this release writes to GitHub. See [Safety](#safety).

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
| (a) Contribute to others' repos | scan, triage, claim, implement, independent review, PR, babysit until merged | scan, plan (`run --dry-run`) and agent resolution done; write steps on the roadmap |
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
gh assistant run repo#123 --dry-run              # the full job plan, no side effects
gh assistant status                              # jobs on disk
```

## Commands

| Command | What it does |
|---|---|
| `agents [--json] [--timeout 20s]` | Detects `codex` and `claude` (Claude Code), reads each live model catalog with a per-CLI timeout (a failing CLI is reported, not fatal) and resolves every role pool, marking unavailable entries. |
| `bind <owner/repo> [--write] [--id ID] [--json]` | Drafts a profile with the evidence for each field. Prints by default; `--write` saves it to the local config. If you have no fork it prints the `gh repo fork` command it would run, but does not run it. |
| `scan [--repo ID] [--json] [--limit N] [--mark-seen]` | Lists open issues and applies hard filters: an active `Claim:`/`Take over:` comment (`Abandon:` releases it; stale claims are flagged), a linked open PR in the same repository, an assignee, RFC/design discussions, labels that mean "waiting for the reporter". Scores the rest by profile paths and keywords and maintainer follow-ups. `--mark-seen` records what was shown in `seen/<repo>.json`. |
| `status [--json]` | Lists jobs in `jobs/*.json` (atomic writes, schema-versioned). |
| `run <repo>#<issue> --dry-run [--json] [--offline]` | Builds the job plan: pinned agents and fallbacks per role, checkout and worktree, branch, claim text rendered from the profile, verify commands, PR template, fork remote check, claim limit. Without `--dry-run` it stops with "not implemented in phase 1". |

Global: `--config FILE`. Data directory: `$GH_ASSISTANT_HOME`, default `~/.gh-assistant`.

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
- **Profiles.** There are no built-in repositories. A profile starts from safe defaults (no claim comments, merge
  the base branch, never force-push, English, Conventional Commits) and `bind` refines it. Fields you set replace
  defaults, nested objects merge field by field, arrays replace, unknown fields are errors.
  [`examples/profiles/`](examples/profiles) has hand-written profiles for two public repositories.

## Safety

Phase 1 cannot write to GitHub, enforced twice in code:

1. Every GitHub write (comment, push, pull request) must go through one interface, `githubWriter` in
   `internal/plan`. The phase-1 implementation refuses every call with `ErrWriteRefused`.
2. Every `gh`/`git` invocation passes a read-only allowlist in `internal/ghx` before a process starts.
   `gh issue comment`, `gh pr create`, `gh repo fork`, `git push`, REST calls with fields (which `gh` turns into a
   POST), non-GET methods and GraphQL mutations are refused.

`run` without `--dry-run` returns "not implemented in phase 1". Local writes are limited to the config
(`bind --write`) and the seen state (`scan --mark-seen`).

Extensions are not verified by GitHub; review the source before installing, as with any extension.

## Roadmap

- (a) Triage agent with structured output; claim comments with intent/receipt records and read-back, renewal and
  `Abandon:`; worktrees; the implement/review loop (separate sessions, bounded rounds, pool fallback on failure or
  quota); submit (merge the base branch, push to the fork, open the PR from the template); babysit and `watch`.
- (b) Merge gate, (c) CI on-call, (d) issue triage.
- More agent CLIs (provider interface: detect, model catalog, run).
- Per-stage gates (`auto` / `confirm` / `off`); actions that involve other people's identity or personal data always
  go to a human.

## License

[MIT](LICENSE). Contributions welcome, see [CONTRIBUTING.md](CONTRIBUTING.md).

"GitHub" is a trademark of GitHub, Inc. This project is not affiliated with or endorsed by GitHub.
