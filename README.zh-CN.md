# Assistant for GitHub

**一个给你的 GitHub 仓库值班的 agent。**

`gh-assistant` 是一个 [GitHub CLI](https://cli.github.com/) 扩展。把仓库绑定给它，它就用你本机已有的 coding agent CLI（Codex 和 Claude Code），按每个仓库自己的贡献规则替你干活。它在本机运行，用你的 `gh` 登录态，是一个只依赖 Go 标准库的单文件程序。

[English](README.md) · [设计文档](docs/design.zh-CN.md)

> 状态：**Phase 1，只读。** 这一版不会向 GitHub 写入任何东西，见[安全](#安全)。

## 为什么

给一个活跃的仓库做好贡献，远不止写补丁：要找到没人认领的 issue，按项目要求认领，先写一个会失败的测试，找独立的评审，保持分支可合并，回复评审意见，盯着 CI 直到合入。维护自己的仓库也是同样的形状：凭证据评审进来的 PR，分清真正的 CI 失败和偶发抖动，整理 issue。这些循环足够机械，值得自动化；又足够重要，必须谨慎地自动化。`gh-assistant` 把它们做成明确、有边界的流水线，凡是代表你对外发言的步骤都可以设人工闸门。

## 能力分层

所有能力共享同一个基础：

- **仓库绑定。** 每个仓库一份 profile：认领协议、提交与 PR 约定、验证命令、更新策略（合并默认分支还是 rebase、能否强推）、扫描提示。`gh assistant bind` 从仓库自己的 `CONTRIBUTING`、`AGENTS.md`/`CLAUDE.md`、PR 模板、`CODEOWNERS`、构建清单和提交历史起草它。
- **多 agent 池。** 每个角色（triage、implement、review、reply）一个有序的 `provider:model[@effort]` 池，按 CLI 的实时模型目录核验。Job 入队时把选择固定下来（程序路径、模型、推理强度），之后改配置只影响新 Job。

| 层 | 做什么 | 状态 |
|---|---|---|
| (a) 给别人的仓库做贡献 | 扫描、判断、认领、实现、独立评审、开 PR、跟进到合并 | 扫描、计划（`run --dry-run`）和 agent 解析已完成；写操作步骤在路线图上 |
| (b) 自己仓库的合并闸门 | 基于证据的评审（P0–P3 问题分级）、变异检查、merge-tree 验证，闸门全过才合并 | 路线图 |
| (c) CI 值班 | 把失败分成"改动引起"和"无关抖动"；能修就修，否则开跟踪 issue 并请求重跑；冲突时合并默认分支解决 | 路线图 |
| (d) Issue 整理 | 去重、请报告者给复现、开后续 issue | 路线图 |

## 安装

```sh
gh extension install yintamaa/gh-assistant
gh assistant --help
```

从源码安装（目录名必须是 `gh-assistant`）：

```sh
make build              # 生成 ./gh-assistant
gh extension install .  # 把当前目录链接为 `gh assistant`
```

构建只需要 Go 1.21 及以上。`make dist` 在 `dist/<os>-<arch>` 生成 darwin/linux 的 amd64/arm64 二进制，也就是发布流程上传给 `gh extension install` 用的布局。

## 快速开始

```sh
gh assistant agents                              # 有哪些 agent CLI 和模型可用
gh assistant bind owner/repo                     # 从仓库文档起草 profile（只打印）
gh assistant bind owner/repo --write             # 保存到 ~/.gh-assistant/config.json
gh assistant scan --repo repo                    # 候选 issue，以及每个被排除的原因
gh assistant run repo#123 --dry-run              # 完整的 Job 计划，没有副作用
gh assistant status                              # 磁盘上的 Job
```

## 命令

| 命令 | 作用 |
|---|---|
| `agents [--json] [--timeout 20s]` | 检测 `codex` 和 `claude`（Claude Code），限时读取每个 CLI 的实时模型目录（某个 CLI 失败只报告、不中断），解析每个角色的池并标出不可用条目。 |
| `bind <owner/repo> [--write] [--id ID] [--json]` | 起草 profile，并给出每个字段的依据。默认只打印；`--write` 写入本地配置。没有 fork 时打印将会执行的 `gh repo fork` 命令，但不执行。 |
| `scan [--repo ID] [--json] [--limit N] [--mark-seen]` | 列出 open issue 并做硬过滤：有效的 `Claim:`/`Take over:` 评论（`Abandon:` 视为释放，过期认领会注明）、同仓库关联的 open PR、assignee、RFC/设计讨论、"等待报告者"类标签；其余按 profile 的路径、关键词和维护者开的 follow-up 打分。`--mark-seen` 才把本次结果记到 `seen/<repo>.json`。 |
| `status [--json]` | 列出 `jobs/*.json`（原子写、带 schema 版本）。 |
| `run <repo>#<issue> --dry-run [--json] [--offline]` | 生成 Job 计划：每个角色固定的 agent 与后备、checkout 与 worktree、分支、按 profile 渲染的认领文本、验证命令、PR 模板、fork remote 核对、认领数上限。不带 `--dry-run` 时返回 "not implemented in phase 1"。 |

全局参数 `--config FILE`。数据目录为 `$GH_ASSISTANT_HOME`，默认 `~/.gh-assistant`。

## 配置

`~/.gh-assistant/config.json`：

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

- **池**格式为 `provider:model[@effort]`，逗号分隔，按顺序尝试，最多 8 个。模型 ID 必须出现在 `gh assistant agents` 列出的实时目录里，不做猜测。以 `-` 开头、含空白或逗号的 ID 会被拒绝，防止它变成 CLI 参数。推理强度：codex 为 `minimal`–`xhigh`，claude 为 `low`–`max`。
- **评审独立。** `review` 与 `implement` 池完全相同时会告警（自己审自己）；确实要这样就设 `"allowSameReviewPool": true`。
- **身份**在运行时推出：登录名来自 `gh api user`，姓名和邮箱来自 `git config`，邮箱缺省时用 `<id>+<login>@users.noreply.github.com`。可以用 `"identity": {"github": "your-github-login", "name": "...", "email": "..."}` 覆盖。
- **工作目录。** checkout 默认放在 `<workdir>/<owner>/<repo>`，每个 issue 的 worktree 为 `<workdir>/<owner>/<repo>-<issue>`；profile 的 `checkout` 可以覆盖。
- **Profile。** 没有内置仓库。profile 从安全默认值开始（不发认领评论、合并默认分支、绝不强推、英文、Conventional Commits），再由 `bind` 细化。写出的字段替换默认值，嵌套对象按字段合并，数组整体替换，未知字段报错。[`examples/profiles/`](examples/profiles) 里有两个公开仓库的手写 profile。

## 安全

Phase 1 无法向 GitHub 写入，代码里有两层保证：

1. 所有对 GitHub 的写操作（评论、推送、PR）只能经过 `internal/plan` 里唯一的 `githubWriter` 接口；Phase 1 的实现对每次调用都返回 `ErrWriteRefused`。
2. 每次 `gh`/`git` 调用在启动进程前都要过 `internal/ghx` 的只读白名单：`gh issue comment`、`gh pr create`、`gh repo fork`、`git push`、带字段的 REST 调用（`gh` 会把它变成 POST）、非 GET 方法和 GraphQL mutation 都会被拒绝。

`run` 不带 `--dry-run` 时返回 "not implemented in phase 1"。本地写入只有配置（`bind --write`）和扫描去重状态（`scan --mark-seen`）。

GitHub 不会审核扩展；和安装任何扩展一样，请先看过源码。

## 路线图

- (a) 输出结构化结果的 triage agent；带意图记录、回执和回读核对的认领评论，续期与 `Abandon:`；worktree；implement/review 循环（独立会话、轮数上限、失败或额度不足时按池顺序退到下一个）；submit（合并默认分支、推到 fork、按模板开 PR）；babysit 与 `watch`。
- (b) 合并闸门、(c) CI 值班、(d) issue 整理。
- 支持更多 agent CLI（provider 接口：检测、模型目录、运行）。
- 每个阶段的闸门（`auto` / `confirm` / `off`）；涉及他人身份或个人信息的动作永远交给人。

## 许可

[MIT](LICENSE)。欢迎贡献，见 [CONTRIBUTING.md](CONTRIBUTING.md)。

"GitHub" 是 GitHub, Inc. 的商标。本项目与 GitHub 无关联，也未获其认可。
