# Assistant for GitHub

**一个给你的 GitHub 仓库值班的 agent。**

`gh-assistant` 是一个 [GitHub CLI](https://cli.github.com/) 扩展。把仓库绑定给它，它就用你本机已有的 coding agent CLI（Codex 和 Claude Code），按每个仓库自己的贡献规则替你干活。它在本机运行，用你的 `gh` 登录态，是一个只依赖 Go 标准库的单文件程序。

[English](README.md) · [设计文档](docs/design.zh-CN.md)

> 状态：**v0.4.0。** 贡献流水线（第 a 层）已能端到端运行，每个阶段都有闸门；认领和提交在写入前会先征求确认。同时提供本地 [Web 控制台](#web-控制台)（`gh assistant serve`）和 token 预算。见[安全](#安全)。

## 为什么

给一个活跃的仓库做好贡献，远不止写补丁：要找到没人认领的 issue，按项目要求认领，先写一个会失败的测试，找独立的评审，保持分支可合并，回复评审意见，盯着 CI 直到合入。维护自己的仓库也是同样的形状：凭证据评审进来的 PR，分清真正的 CI 失败和偶发抖动，整理 issue。这些循环足够机械，值得自动化；又足够重要，必须谨慎地自动化。`gh-assistant` 把它们做成明确、有边界的流水线，凡是代表你对外发言的步骤都可以设人工闸门。

## 能力分层

所有能力共享同一个基础：

- **仓库绑定。** 每个仓库一份 profile：认领协议、提交与 PR 约定、验证命令、更新策略（合并默认分支还是 rebase、能否强推）、扫描提示。`gh assistant bind` 从仓库自己的 `CONTRIBUTING`、`AGENTS.md`/`CLAUDE.md`、PR 模板、`CODEOWNERS`、构建清单和提交历史起草它。
- **多 agent 池。** 每个角色（triage、implement、review、reply）一个有序的 `provider:model[@effort]` 池，按 CLI 的实时模型目录核验。Job 入队时把选择固定下来（程序路径、模型、推理强度），之后改配置只影响新 Job。

| 层 | 做什么 | 状态 |
|---|---|---|
| (a) 给别人的仓库做贡献 | 扫描、判断、认领、实现、独立评审、开 PR、跟进到合并 | 已实现（`run`、`babysit`、`watch`） |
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
gh assistant run owner/repo#123 --dry-run        # 完整的 Job 计划，没有副作用
gh assistant run owner/repo#123                  # 执行；认领前和开 PR 前会先征求确认
gh assistant babysit                             # 对打开的 PR 跑一轮（CI、冲突、评审意见）
gh assistant watch                               # 持续扫描与跟进，直到 Ctrl-C
gh assistant status                              # 磁盘上的 Job
gh assistant serve --open                        # 在本地 Web 控制台里查看同一份 Job 和配置
```

## 命令

| 命令 | 作用 |
|---|---|
| `agents [--json] [--timeout 20s]` | 检测 `codex` 和 `claude`（Claude Code），限时读取每个 CLI 的实时模型目录（某个 CLI 失败只报告、不中断），解析每个角色的池并标出不可用条目。 |
| `bind <owner/repo> [--write] [--id ID] [--json]` | 起草 profile，并给出每个字段的依据。默认只打印；`--write` 写入本地配置。没有 fork 时打印将会执行的 `gh repo fork` 命令，但不执行。 |
| `scan [--repo ID] [--json] [--limit N] [--mark-seen]` | 列出 open issue 并做硬过滤：任何提到认领或接手的评论（`claim`/`claims`/`claimed`/`claiming`、`take over`、`I'll take this`、`I will take/pick up/work on this`、`picking this up`、`认领`、`接手`；`Abandon:` 视为释放，过期认领会注明）、同仓库关联的 open 或已合并 PR（关闭引用、交叉引用、connected 事件）、assignee、RFC/设计讨论、跟踪类 issue（标题以 `Tracking:` 开头或带 `tracking` 标签）、"等待报告者"类标签、scope 在 `scan.skipScopes` 中的 `type(scope): ...` 标题，以及批量开出的 issue（同一作者 `scan.batchSize` 个及以上、相邻两个间隔不超过 `scan.batchMinutes`）；其余按 profile 的路径、关键词和维护者开的 follow-up 打分。创建超过 `scan.maxAgeHours` 的 issue 仍会列出，但标记为 `~`，`watch` 不会把它当作新 issue 报告。`--mark-seen` 才把本次结果记到 `seen/<repo>.json`。 |
| `status [--json]` | 列出 `jobs/*.json`（原子写、带 schema 版本）。 |
| `run <owner/repo>#<issue> [--dry-run] [--yes] [--until STAGE]` | 创建 Job（此时固定 agent）或从中断处继续，然后执行下表各阶段。`--dry-run` 只打印计划；`--yes` 批准需确认的闸门；`--until` 在指定阶段后停下。 |
| `babysit [<repo>#<issue>] [--yes]` | 对打开的 PR 跑一轮：有冲突就合并默认分支；改动引起的 CI 失败（check run 和 commit status）就修，无关的失败请维护者重跑；处理新的评审意见。已合并或关闭的 PR 标记完成并清理 worktree。 |
| `abandon <repo>#<issue> --reason TEXT [--yes]` | 在有效认领下发 `Abandon: <原因>` 并停止 Job。 |
| `usage [--days 7\|30] [--by day\|model\|project\|provider\|job] [--scope all\|own] [--json]` | 统计本机所有 Claude Code 和 Codex 会话以及 gh-assistant 自身调用的 token 用量，并给出当天的预算状态。运行前先刷新用量索引；`--scope own` 只统计 gh-assistant 自身的调用。见[用量与预算](#用量与预算)。 |
| `serve [--addr 127.0.0.1:7777] [--open]` | 运行本地 Web 控制台（见 [Web 控制台](#web-控制台)），直到 Ctrl-C。非回环地址的 `--addr` 还需要 `--allow-remote`。 |
| `watch [--once] [--yes]` | 每 `watch.scanSeconds` 扫描新 issue（忽略创建不到 `watch.graceSeconds` 或超过 profile 中 `scan.maxAgeHours` 的 issue），报告新候选（开启 `watch.autoRun` 时直接创建 Job），续期认领，并每 `watch.babysitSeconds` 跟进一次打开的 Job（autoRun 的 Job 之间也会穿插进行）。每一轮开始前重新读取配置，闸门、池、profile、`repos` 和间隔的修改从下一轮起生效；配置无效时只报告一次，并继续使用上一份有效配置。`--once` 在本轮有任何操作失败时以非零退出。 |

### 流水线阶段

| 阶段 | 做什么 | 默认闸门 |
|---|---|---|
| triage | 重新检查扫描过滤条件，克隆或拉取 checkout，让 triage agent 在 `origin/<默认分支>` 的临时快照里给出 `fit`、`reason`、`location`、`size`、`plan`、`eta` 和风险等级；不合适就带着原因丢弃。 | auto |
| claim | 发之前再查一次是否已有他人认领或关联 PR，遵守 `activeClaimsPerRepo`；按 profile 模板发认领评论，PR 开出前每 `renewHours` 续期。 | **confirm** |
| worktree | 从上游默认分支建 `<checkout>-<issue>`，分支 `fix/<issue>-<slug>`（checkout 的 `origin` 必须是上游）。流水线的每个提交都以 `-c user.name/user.email` 带上你的身份，不写任何 git 配置。 | auto |
| implement | implement agent 先写会失败的测试再修复；运行 profile 的验证命令；提交改动。 | auto |
| review | 由另一个 agent 评审（codex 评审者用 `codex review --base <默认分支>`，没有发现问题的结果还要经过一次结构化评审确认才算通过）；P0–P2 问题交回 implement，最多 `reviewRounds` 轮，超过就停下交给你。评审通过后分支若有变化（agent 解决了冲突，或你自己提交了改动），submit 前会重新评审；babysit 做的改动在推送前也会先评审。 | auto |
| submit | 合并最新默认分支（只有 profile 要求才 rebase），重跑验证，推到你的 fork，按模板开 PR 并带 `Fixes #N`，需要但无权添加的标签请维护者加。 | **confirm** |
| babysit | 见上面的 `babysit`；要求重新设计、拆分或关闭时停下交给你；PR 被改投到其他分支，或有人向 PR 分支推送时也会停下。 | auto |
| done | 清理 worktree，记录结果。 | auto |

Job 会停在 `waiting`（闸门或限额）、`blocked`（需要你处理，`status` 会显示原因）、`discarded` 或 `done`；再次运行会从记录的阶段继续。

全局参数 `--config FILE`。数据目录为 `$GH_ASSISTANT_HOME`，默认 `~/.gh-assistant`。

## Web 控制台

`gh assistant serve` 在本地打开一个控制台，读写的是 CLI 用的同一份 Job 文件和配置。它是另一个前端，不是第二套引擎：所有动作都经过与 `run` 相同的流水线函数、Job 锁和受控写入口，所以可以一边在终端里跑 `watch`，一边在浏览器里处理。

```sh
gh assistant serve --open
# gh-assistant console: http://127.0.0.1:7777/?token=…
```

![看板：按等待对象分组的 Job](docs/images/console-board.png)

- **看板（Board）。** 每个 Job 一行，按它在等谁分组：*Needs you*（待批准的闸门，以及可原地 *Resume* 或 *Abandon* 的已停止 Job）、*In progress*、*Waiting on maintainers*（agent 已无事可做、等维护者处理的 PR）和 *Done*。每行显示状态、issue 与 PR，以及最新事件或闸门将要发出的文本；可按状态、仓库或关键词筛选。
- **待处理（Needs you）。** 每个等待确认的闸门，以及它将要写出的原文：认领评论、PR 标题和描述，或 babysit 的回复。*Approve* 经写入口发出，并像 `run` 一样继续跑到下一个闸门；*Edit text* 可先修改，发出的就是改后的文本；*Reject* 带上原因停下 Job，不写任何东西。停下等你处理的 Job 列出原因，可 *Resume* 或 *Abandon*。
- **Job 详情。** 阶段时间线、固定的 agent（provider、模型、推理强度）、评审轮次与问题、写入账本（意图、回读、回执及时间）、issue 和 PR 链接，以及每个 agent 与验证日志的末尾，均以纯文本显示。
- **仓库（Repos）。** 已绑定的 profile，可编辑安全字段：闸门、`activeClaimsPerRepo`、扫描路径和关键词、验证命令、认领模板。修改由同一个配置解析器校验；加载之后配置文件若被改过，保存会被拒绝。*Bind a repository* 运行只读的 bind 草稿，确认后才保存。
- **Agent。** 检测到的 CLI、实时模型目录和角色池，以及 `agents` 会打印的告警。池的修改经池解析器和模型目录校验；不可用的条目需要明确点 *Save anyway*。
- **Watch。** `watch` 是否在运行（它在 `watch.json` 里维护心跳）、最近一次扫描和 babysit 的时间，以及上次扫描看过的 issue 和各自被跳过的原因。

![待处理：发出前先看到 PR 的原文](docs/images/console-needs-you.png)

页面可见时每隔几秒轮询一次 JSON API。它只用 Go 标准库和内嵌文件实现（不需要 Node 工具链，不依赖 CDN），离线可用，跟随系统的浅色或深色主题。

控制台提供英文和简体中文界面。侧边栏底部（窄屏时在右上角）的 *English / 中文* 开关可随时切换，页面原地重绘，无需刷新；未保存过选择时按浏览器语言决定（`zh*` 显示中文）。数字、日期和相对时间按所选语言格式化。数据本身不翻译：issue 标题、评论与 PR 文本、日志、仓库名和模型名均保持原样。

安全：

- 只监听 `127.0.0.1`。非回环地址需要同时显式给出 `--addr` 和 `--allow-remote`；此后任何能访问到它并持有 token 的人都能以你的身份操作。而且明文 HTTP 会让 token 和会话 cookie 不加密地经过网络。更安全的做法是用 SSH 隧道访问回环监听（`ssh -L 7777:127.0.0.1:7777 host`）。这种模式下，控制台不能设置验证命令（会作为 shell 命令运行），无论是编辑 profile 还是保存带验证命令的 bind 草稿；`Host` 只接受本机自己的地址。
- 每次启动在 URL 中打印一个新的随机 token。打开该地址时 token 被换成 `HttpOnly`、`SameSite=Strict` 的会话 cookie，外加一个会话密钥：页面从 URL 片段（不会发给任何服务器）取得它并存在本源的存储里；token 随即从地址栏移除。每个 API 调用两者都要。浏览器会把 cookie 发给同一主机的所有端口，正是这个密钥让收到 cookie 的其他本地服务无法使用控制台。
- `Host` 头不是服务自身地址的请求一律拒绝（防 DNS rebinding）。修改必须是同源的 `POST`，带 JSON 正文；每个请求都带会话密钥。
- 没有任何接口会执行你传入的命令。可做的动作就是流水线自己的：批准、拒绝、继续、放弃；配置修改经配置解析器校验。已在运行的 `watch` 会在下一轮读取修改后的配置。批准后仍然是先记意图、写入、回读、再记回执，并且只放行你看到原文的那个闸门：闸门被重新准备过，或已不再是 `confirm`，就什么也不运行。修改后的 PR 描述必须保留 `Fixes #N`。
- issue 标题、评论、PR 文本和日志一律按纯文本渲染，从不当作 HTML，并有严格的 Content-Security-Policy。

## 用量与预算

`gh assistant usage` 和控制台的 **Usage** 页按四类统计 token（输入、输出、缓存写入、缓存读取），来源有两个：

- **本机所有 agent 会话**，只读 CLI 自己的日志：Claude Code 的 `$CLAUDE_CONFIG_DIR/projects/**/*.jsonl`（默认 `~/.claude`，含 subagent 日志）和 Codex 的 `$CODEX_HOME/sessions/YYYY/MM/DD/rollout-*.jsonl`（默认 `~/.codex`）。同一条 Claude 消息会出现在多行里（每个内容块一行，恢复或分叉的会话中还会再出现），按消息 ID 和请求 ID 只计一次，取各项的最大值；Codex 会话按累计总量计算，每天只计当天的增量。`$GH_ASSISTANT_HOME/usage/` 下的增量索引记录每个文件读到的位置，重复扫描只读新追加的内容；文件被截断或替换时从头重读，已计过的行不会重复计数。索引按 agent、模型、项目（会话工作目录所在仓库或文件夹的名字）和日期汇总，会话位于 Job worktree 内时还记录对应的 Job。不保存任何提示词或回复内容，只保存计数、模型、日期、项目名和会话 ID 的哈希。
- **gh-assistant 自身的调用**，按次记录在 Job 文件里，来自 CLI 的结构化输出（`codex exec --json` 与 `claude -p --output-format json` 的 usage；`codex review` 的用量从它留下的会话日志读取）。索引还没刷新时，Job 详情页也能按角色显示这些用量。

预算只约束 gh-assistant 自身的调用，`0` 表示不限。预算统计输入、输出和缓存写入：缓存读取占 agent token 的大头但很便宜，默认不计入，`countCacheReads` 设为 `true` 时才计入（用量统计仍显示全部四类）：

```json
"budget": { "perJobTokens": 2000000, "perDayTokens": 10000000, "perRepoDayTokens": 5000000, "claudeMaxTurns": 60, "countCacheReads": false }
```

以上即默认值。每次调用 agent 之前和拿到结果之后都会检查预算；预算用尽时不会换池里的下一个 agent 再试。超出 `perJobTokens` 的 Job 停下等人处理，原因为 `token budget exceeded (…)`。`perDayTokens` 和 `perRepoDayTokens` 按本地日期计算：Job 触及其中任一项时以同样的原因进入等待，`watch` 继续扫描、续期认领，但在本地午夜之前不再启动或继续任何 agent 工作。babysit 期间照常进行：读取 PR、CI 和评论，把已合并或关闭的 Job 标记完成并清理，合并默认分支，这些都不需要 agent；需要 agent 的步骤则进入等待。午夜之后，`watch` 像对待其他等待中的 Job 一样恢复它们（开启 `watch.autoRun` 时，或 Job 处于 babysit 阶段时），期间未标记为已见的新候选也会被启动。调高限额后，可以在控制台点 Resume 或用 `run` 提前继续。Job 文件无法读取时，当天用量视为未知，日预算会暂停 agent 工作，直到文件修复。你自己的 Claude Code 和 Codex 会话会一并显示，但从不计入预算。`claudeMaxTurns` 会传给 `claude -p --max-turns`；agent 超时设置不变。

只看 gh-assistant 自身的用量：在 Usage 页顶部选择“仅 gh-assistant”（选择会被记住），或运行 `gh assistant usage --scope own`，或调用 `GET /api/usage?days=N&scope=own`。此时每个部分都只统计 Job 文件记录的用量（含评审会话）：合计、token 类型、按日网格、按 agent、按模型、按项目（即 Job 所属仓库）和按 Job。默认范围 `all` 为全机报告。

![用量：本机所有 agent、按日网格和 gh-assistant 预算](docs/images/console-usage.png)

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
  "gates": { "claim": "confirm", "submit": "confirm" },
  "watch": { "scanSeconds": 90, "graceSeconds": 60, "babysitSeconds": 3600, "autoRun": false },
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
- **闸门。** 每个阶段可设 `auto`、`confirm` 或 `off`。claim 和 submit 默认 `confirm`：在终端里会询问，否则 Job 等到你用 `--yes` 重跑或在控制台里批准。确认闸门会先准备好它要批准的原文（认领评论、PR 标题和描述），阶段发出的就是这段文本。`babysit` 设为 `confirm` 时，每轮先询问，对评审意见的普通回复也要等批准后才发。`off` 会跳过 claim，对其他阶段则暂停 Job；worktree、implement、review、done 不能关闭。
- **风险等级。** 每个 Job 在 triage 时定级为 P0（高危）、P1（低危）或 P2（无风险），submit 前再按 diff 判定一次，等级只升不降。等级衡量的是无人值守时出错的代价：P2 不改变项目行为（测试、文档）；P1 只在 issue 要求的那一处改变行为，并有测试证明；P0 合入后出错代价大（安全、数据、协议），或替维护者做决定（公开 API、配置项、默认值、依赖、CI、构建、profile 的 `risk.highPaths`、方案未定），或难以评审（改动大、跨模块）。`risk.confirm` 指定各等级在哪里需要你确认：`start`（认领之前；不发认领评论时为建 worktree 之前）和 `submit`。默认值：

  ```json
  "risk": { "confirm": { "P0": ["start", "submit"], "P1": ["submit"], "P2": [] } }
  ```

  风险检查点只会把 `auto` 闸门变成 `confirm`，不会放宽 `gates`。想让低危改动自动跑完，设 `"P1": []`。仓库的核心路径写在它的 profile 里：`"risk": { "highPaths": ["server/internal/assistant/", "schema/*"] }`。详见[设计文档第 6.1 节](docs/design.zh-CN.md#61-风险等级)。
- **Profile。** 没有内置仓库。profile 从安全默认值开始（不发认领评论、合并默认分支、绝不强推、英文、Conventional Commits），再由 `bind` 细化。写出的字段替换默认值，嵌套对象按字段合并，数组整体替换，未知字段报错。[`examples/profiles/`](examples/profiles) 里有两个公开仓库的手写 profile。
- **扫描过滤**写在 profile 的 `scan` 对象里，与打分用的 `paths`、`keywords` 并列：

  ```json
  "scan": { "maxAgeHours": 6, "skipScopes": ["web", "ios"], "batchSize": 3, "batchMinutes": 15 }
  ```

  `maxAgeHours`（默认 6，`0` 表示关闭）限定 `watch` 把哪些 issue 当作新 issue 报告：较新的 issue 被关闭后，更早的 issue 会滑进列表窗口，不应被误判为新 issue；`scan` 仍会列出它们并标记 `~`，`run` 也仍然接受。`skipScopes`（默认为空）排除标题形如 Conventional Commit、且 scope（按 `,` 和 `/` 拆分）属于你不参与的领域的 issue，例如 `feat(web/chat): ...`。`batchSize` 和 `batchMinutes`（默认 15 分钟内 3 个，`batchSize: 0` 表示关闭）排除同一作者批量开出的 issue，这类 issue 通常是计划内的工作；只在一次扫描读到的 issue 之间比较。
- **重新加载。** `watch` 在每一轮扫描或 babysit 之前重新读取并校验配置。有效的修改从该轮起生效（agent 池只影响之后创建的 Job，已有 Job 保留固定的 agent）；配置无效、文件为空或被删除时，每种错误只记录一次，继续使用上一份有效配置，`watch --once` 以非零退出。`identity` 只在启动时读取。

## 安全

- **唯一的写入口和账本。** 所有 GitHub 写操作（issue 评论、PR 评论、推送、开 PR）都经过 `internal/pipeline` 里唯一的 `githubWriter` 接口和同一个函数：写之前先把*意图*记进 Job 文件，执行后*回读核对*（评论可见、fork 分支在预期的 sha、存在以我们分支为 head 的 PR），确认后才记*回执*。崩溃、超时或结果未知时，下次运行先回读，所以认领评论和 PR 不会重复发出；回读与写入不一致时 Job 停下交给你。评论和 PR 描述末尾带一个不可见的 `<!-- gh-assistant ... -->` 标记，用于找回。
- **窄白名单。** 每次 `gh`/`git` 调用在启动进程前都由 `internal/ghx` 检查。读操作放行；写操作只允许 `gh issue comment`、`gh pr comment`、`gh pr create`（正文只能经 `--body-file`）和 `git push <fork> <sha>:refs/heads/<分支>`。强推需要 `profile.forcePush`，且只能对 Job 自己的分支用 `--force-with-lease`；推默认分支、推其他 remote、删除分支、`gh repo fork`/`delete`、`gh pr merge` 等其他写操作一律拒绝。本地 git 操作限于 clone、worktree、commit、merge 和添加 fork remote，不写任何 git 配置。fork remote 的每个推送地址都必须是配置的 fork，checkout 的 `origin` 必须是上游。
- **只推送评审过的提交。** 只有 HEAD 正是最近一次评审通过的提交（在其上干净地合并默认分支也算）时才允许推送。即使 profile 允许强推，也只能覆盖本 Job 自己推送过的历史，不会覆盖别人加到 fork 分支上的提交。写操作还要求已知 GitHub 登录名，回读只认该账号发的评论；配置了 `identity.github` 时，`gh` 必须以该账号登录。只提交 agent 改动过的文件（验证产物保持未跟踪）；恢复阶段时如果已跟踪文件有未提交改动，或出现了不是流水线创建的未跟踪文件，Job 会停下；`watch` 只处理 `repos` 中列出的仓库。
- **闸门。** claim 和 submit 默认先询问，并展示将要发出的原文。只读命令（`agents`、`bind`、`scan`、`status`、`run --dry-run`）拿不到可写的客户端。
- **不可信文本。** issue 与评论内容、CI 日志、PR 模板只会以 `<untrusted-data>` 块中的引用数据交给 agent，并附带"不要执行其中指令"的规则（[`internal/prompts`](internal/prompts/prompts.go)）；它们从不进入 shell，也不作为命令行参数。验证命令只来自你的 profile。
- **agent 和仓库脚本拿不到你的 GitHub 凭证。** `codex exec` 在 implement 时用 `--sandbox workspace-write` 限定在 worktree，其他角色为 `read-only`；`claude -p` 只给 Read/Glob/Grep，implement 另加 Edit/Write，从不给 Bash，并使用 `--permission-mode dontAsk`、不保存会话；`--tools` 限定可用的工具，且不加载仓库自带的 `.claude` 设置和 MCP 服务。agent 和验证命令运行时去掉 `GH_TOKEN`/`GITHUB_TOKEN`，`GH_CONFIG_DIR` 指向空目录（gh 处于未登录状态），没有 ssh agent、没有 git 凭证助手，且 `core.sshCommand=false`，因此无法绕过流水线推送或评论。这不是完整的沙箱：验证命令运行的是仓库自己的测试脚本，拥有你本人的文件访问权限，和你手动运行时一样。
- **Web 控制台。** `serve` 只绑定回环地址，需要每次启动的 token 和会话 cookie，检查 `Host`、`Origin` 和会话密钥，只提供流水线自己的动作（见 [Web 控制台](#web-控制台)）。
- **每个 Job 同时只有一个进程。** `run`、`babysit`、`abandon`、`watch` 和控制台都会取得该 Job 的独占锁，并在锁内重新读取 Job 文件，两个进程不会同时处理同一个 Job。

GitHub 不会审核扩展；和安装任何扩展一样，请先看过源码。

## 路线图

- 自己仓库的 (b) 合并闸门、(c) CI 值班，以及 (d) issue 整理。
- 用变异检查验证"去掉修复后测试会失败"，而不是只信 agent 的报告。
- 代为创建 fork（单独的闸门）；目前 submit 遇到没有 fork 会停下并打印 `gh repo fork` 命令。暂不支持组织名下的 fork（`gh pr create --head` 只接受用户）。
- 在操作系统级沙箱中运行验证命令；目前它们以你的用户身份运行，环境中去掉了 GitHub 凭证，但仍有你的文件访问权限。
- 支持更多 agent CLI（provider 接口：检测、模型目录、运行）。
- 涉及他人身份或个人信息的动作永远交给人。

## 许可

[MIT](LICENSE)。欢迎贡献，见 [CONTRIBUTING.md](CONTRIBUTING.md)。

"GitHub" 是 GitHub, Inc. 的商标。本项目与 GitHub 无关联，也未获其认可。
