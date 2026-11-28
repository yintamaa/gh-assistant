# Contributing

Thanks for helping. A few rules keep this project easy to review and safe to run.

- **Open an issue first** for anything larger than a small fix, so the approach can be agreed before you write it.
- **Standard library only.** No third-party Go modules. The module targets Go 1.21.
- **Tests with the change.** Bug fixes come with a test that fails without the fix. Tests must not touch the network
  or the real home directory: inject a fake `ghx.Runner`, use `t.TempDir()` and fake `PATH` entries.
- **Keep the write guard intact.** Anything that writes to GitHub goes through `githubWriter`, and the read-only
  allowlist in `internal/ghx` must keep refusing write commands. Changes that relax either need an issue first.
- **Check before you push:** `make check` (gofmt, `go vet`, `go test`).
- **Commits:** Conventional Commits (`fix(scan): ...`, `feat(bind): ...`), one logical change per commit. Update
  the branch by merging `main`; do not force-push a branch under review.
- **Docs:** user-facing changes update `README.md` and, where it applies, `README.zh-CN.md` and `docs/`.

By contributing you agree that your contributions are licensed under the [MIT License](LICENSE).
