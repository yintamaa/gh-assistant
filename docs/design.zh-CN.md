# 设计

Assistant for GitHub（`gh-assistant`）是一个你可以把仓库绑定给它的值班 agent。它作为 GitHub CLI 扩展在本机运行，驱动本机已安装的 agent CLI（`codex` 和 `claude`），所有涉及 GitHub 的操作都通过 `gh` 和 `git` 完成。用 Go 编写，只依赖标准库。

[English](design.md)

## 1. 概念

| 概念 | 含义 |
|---|---|
| 绑定 / profile | 一个仓库的规矩：上游、fork、默认分支、认领协议、提交与 PR 格式、验证命令、更新策略、标签权限、扫描提示 |
| Candidate | 扫描得到的候选 issue，带打分和排除原因 |
| Job | 针对一个 issue（或 PR）的一次完整流水线，状态持久化在数据目录 |
| Stage | Job 的阶段：triage → claim → implement → review → submit → babysit → done |
| Agent 池 | 某个角色可用的有序列表 `provider:model[@effort],…` |
| Execution | Job 入队时固定的程序、模型、推理强度；之后改配置不影响它 |

## 2. 能力分层

所有层共享两个基础：**仓库绑定**（第 3 节）和**多 agent 池**（第 4 节）。

**(a) 给别人的仓库做贡献。** 扫描 → 判断 → 认领 → 实现 → 独立评审 → 提交 → 跟进到合并。Phase 1 实现了其中的只读部分：扫描、agent 解析和 Job 计划。

**(b) 自己仓库的合并闸门**（路线图）。agent 评审进来的 PR，每个问题都必须有证据（文件、行号、复现方式），按 P0–P3 分级。变异检查确认 PR 的测试在去掉改动后会失败；`git merge-tree` 确认结果能干净地合进当前基线。所有闸门都通过才合并，否则带着证据交给人。

**(c) CI 值班**（路线图）。结合失败的测试、diff 和基线分支上的失败历史，把每个失败分成"改动引起"和"无关抖动"。改动引起的在分支里修；抖动则开跟踪 issue（或在已有的 issue 下评论）并请求重跑。冲突通过合并默认分支解决。

**(d) Issue 整理**（路线图）。找重复、缺复现时请报告者补充、为评审中拆出来的工作开后续 issue。

## 3. 仓库绑定

`gh assistant bind <owner/repo>` 根据仓库公开的内容起草 profile，只有加 `--write` 才保存：

| 字段 | 来源 |
|---|---|
| `defaultBranch` | 仓库设置 |
| `claim` | 贡献指南或 agent 说明：`Claim:` 协议及其字段（`Plan:`、`ETA:`、`Agent:`）、过期与接管时长；只要求"说一声你在做"则认领为可选；都没有就不发认领评论 |
| `update`、`forcePush` | 明文规定（"合并默认分支"、"绝不强推"、"请 rebase"）；默认合并、不强推 |
| `commit` | 最近的提交标题（Conventional Commits 占比、描述所用语言），或指南里的说明 |
| `language` | 最近提交标题中汉字的占比，没有则看 README 和指南 |
| `prTemplate` | `.github/pull_request_template.md` 及常见的其他位置 |
| `verify` | 指南代码块里的命令；没有则取 Makefile 目标、`package.json` 脚本（按锁文件选择运行器）、`go.mod`、`Cargo.toml` |
| `fork` | 当前用户已有的 fork；没有则打印将要执行的 `gh repo fork` 命令，但不执行 |

每个字段都附带推断依据。profile 总是从安全默认值开始：不发认领评论、合并默认分支、绝不强推、英文、Conventional Commits。checkout 位于 `<workdir>/<owner>/<repo>`（默认 workdir 为 `~/src`），每个 issue 的 worktree 位于 `<workdir>/<owner>/<repo>-<issue>`。

没有内置仓库。`examples/profiles/` 里有两个公开仓库的手写 profile。

## 4. 多 agent 池

- 支持的 CLI：`codex` 和 `claude`（Claude Code）。每个 provider 实现同一个接口：检测程序、读取模型目录、执行一轮；之后可以在这个接口后面接入更多 agent CLI。
- 模型目录从各 CLI 实时读取：codex 走 app-server `model/list`，Claude Code 走 SDK `initialize` 控制请求，都不会启动模型推理。目录读不到、或配置的模型不在目录里，该条目就不可用，不做猜测。
- 每个角色单独配池，按顺序使用，失败或额度不足时退到下一个：
  - `triage`：判断候选是否值得做（便宜、快）
  - `implement`：写代码与测试
  - `review`：独立评审，必须与 `implement` 不同的 provider，至少是不同的会话
  - `reply`：起草评审回复和 PR 描述
- 池条目会做选项注入校验：模型 ID 不能以 `-` 开头，不能含空白、逗号或控制字符；目录中的条目做同样的检查。
- Job 入队时把每个角色解析成 Execution 并随 Job 保存。

## 5. 流水线（第 a 层）

1. **scan**：用 `gh` 轮询候选。硬过滤：有效的 `Claim:`/`Take over:`、同仓库关联的 open PR、assignee、RFC/设计讨论、等待报告者回复。按 profile 的路径与关键词、维护者开的 follow-up、规模打分。fork 中的 open PR、引用该 issue 的已合并 PR、清单类 issue 只作提示。
2. **triage**（agent）：在本地 checkout 上确认问题仍然存在，定位改动位置并估计规模；不合适时记录原因。
3. **claim**：按 profile 的要求在实现之前认领。清单中的一项先单独开 issue。认领过期前续期，放弃时发 `Abandon:`。
4. **implement**（agent）：在独立 worktree 里先写一个能复现问题、修复前会失败的测试，再修复，然后跑 profile 的验证命令。
5. **review**（另一个 agent）：对照基线分支评审；确认的问题交回 implement。循环到干净或到 `reviewRounds` 上限；超过上限就停下交给人。
6. **submit**：合并最新的默认分支（不 rebase，除非 profile 允许否则不强推），推到 fork，按模板开 PR；需要但无权添加的标签请维护者加。
7. **babysit**：有事件时立即、平时定期检查 CI、冲突和评审。冲突就合并默认分支；改动引起的失败就修；无关的抖动请求重跑；评审意见交给 implement/reply。大改、互相矛盾或要求拆分、关闭的情况交给人。
8. **done**：合并或关闭后清理 worktree、释放认领、记录结果。

## 6. 人工闸门

每个阶段可配 `auto`、`confirm` 或 `off`。默认 scan、triage、implement、review 自动；claim 和 submit 在 `activeClaimsPerRepo` 限制内自动。涉及他人身份或个人信息的动作永远交给人。

## 7. 数据与状态

- 数据目录 `~/.gh-assistant/`（`$GH_ASSISTANT_HOME`）：`config.json`、`jobs/<repo>-<issue>.json`（阶段、Execution、评审轮次、PR 号、日志指针）、`seen/<repo>.json`（扫描去重）、`logs/`。
- Job 文件原子写入（临时文件、fsync、rename）并带 schema 版本；更新版本写出的文件拒绝读取，不降级。
- 进程重启后从记录的阶段继续：不重复认领、不重复开 PR。
- 每个对外写操作先写意图记录，成功后写回执；结果未知时先回读核对，再决定是否重试。

## 8. 写保护

Phase 1 不得向 GitHub 写入，代码从结构上保证这一点：

1. 评论、推送、PR 只能经过唯一的 `githubWriter` 接口，Phase 1 的实现拒绝所有调用。
2. `gh`/`git` 运行器在启动进程前用只读白名单检查每次调用：不允许 `gh issue comment`、`gh pr create`、`gh repo fork`、`git push`、带字段或非 GET 的 REST 调用、GraphQL mutation。

Phase 2 会用带意图/回执记录和第 6 节闸门的真实实现替换它。

## 9. 命令

```
gh assistant agents                       # agent CLI、实时模型目录、解析后的角色池
gh assistant bind <owner/repo> [--write]  # 从仓库文档起草 profile
gh assistant scan [--repo ID]             # 候选与排除原因
gh assistant run <repo>#<issue> --dry-run # Job 计划（执行在 Phase 2）
gh assistant status                       # Job 列表
gh assistant watch                        # 路线图：扫描 + babysit 常驻
```

## 10. 原则

这些规则来自在活跃的开源仓库上手工跑通贡献流程的经验。

- **在节奏快的仓库里，先认领再实现。** 认领会过期的项目里，没认领或认领已过期的 issue 几小时内就会被别人拿走；没有有效认领就动手，工作常常白做。
- **先写会失败的测试。** 修复前失败、修复后通过的测试，是证明改动名副其实的最便宜的办法，也约束了评审。
- **评审者不是实现者。** 独立的 agent（不同 provider，至少是新会话）能发现作者上下文掩盖的问题，赶在维护者之前。
- **评审轮数有上限，规则取保守。** 到固定轮数就停下交给人。改动依赖的数据有歧义时，宁可用保守规则，也不要在消费方叠加启发式。
- **合并默认分支；项目不允许就绝不强推。** 改写正在评审的分支会毁掉评审上下文，很多项目明令禁止。
- **做不了的就请人做。** 没有权限加的标签、触发不了的 CI 重跑，请维护者处理，不要绕过。
- **一项一个 issue。** 清单类 issue 里的一行，先单独开 issue 再认领。
- **及时清理。** 多个 worktree 加构建缓存很快就会占满磁盘；完成的 Job 要删掉 worktree 和缓存。

## 11. Phase 1 实现状态

已实现，全部只读：

- 配置：角色池、workdir、限额、身份覆盖和 profile；review 复用 implement 池时告警。
- `agents`、`bind`（打印，或用 `--write` 写入本地配置）、`scan`（`--mark-seen` 只写本地去重状态）、`status`、`run --dry-run`。
- 第 8 节的写保护。

下一步（Phase 2）：输出结构化结果的 triage agent；带意图/回执与续期的认领；worktree 生命周期；有轮数上限、可按池退让的 implement/review 循环；submit；babysit 与 `watch`；第 6 节的闸门。之后是第 (b)、(c)、(d) 层，以及更多 agent CLI（provider 接口：检测、模型目录、运行）。
