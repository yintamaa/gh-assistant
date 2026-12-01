# RISK-LEVELS 自动执行的 issue 风险等级

- 状态：in_progress
- 优先级：P1
- 最近更新：2026-12-01

## 目标与范围

用户要求（2026-12-01）：自动执行的 issue 带危险等级。P2 基本无危险（如单测），P1 低危，P0 高危；
低危与高危的界定由 agent 设计。等级用来决定自动化在哪里停下等人确认。

## 决策

- 三级定义、判定方式与检查点见 `docs/design.md` 第 6.1 节（中文版同节），代码在 `internal/risk`。
- 等级判定两次且只升不降：triage 时 agent 定级，再由 issue 标签、计划路径、规模 L 上调；submit 前按实际 diff 上调。
  理由：计划可能不准，实际要提交的内容才是证据；只升不降避免 agent 低估后被“证据不足”放行。
- 检查点只有 `start`（第一次代表用户发言或写代码之前）和 `submit`，且只把 `auto` 收紧为 `confirm`，
  不放宽 `gates`。理由：`gates` 是用户明确设定的下限，风险只能更保守。
- 默认 `P0: [start, submit]`、`P1: [submit]`、`P2: []`；未定级的 Job 按 P0。
- 风险说明放在闸门的独立字段 `Gate.Risk`，不拼进 `Summary`（避免控制台句式“The submit stage will Risk: …”）；
  `Gate.Token` 包含它，闸门上下文包含等级，等级变化会重新准备闸门，旧批准失效。

## 待确认与风险

- babysit 阶段 agent 推送的修复会评审但不会重新定级（已写入设计文档“尚未覆盖”）。
- 内置高危路径词表（auth、schema、migration 等）可能误报，例如 agent 输出 JSON schema 的 `schema.go`；
  误报只会多一次确认，不会漏放。
- 推送与合并方式待用户确认。

## 验证记录

- `go test ./...`、`go vet ./...`、`gofmt -l` 通过；新增 `internal/risk` 单测与 `internal/pipeline/risk_test.go` 端到端测试。
- 控制台截图（1100 / 1280 / 1440）核对了看板徽标、待你处理页的风险行、作业详情标题徽标与风险面板。

## 推进日志

- 2026-12-01：完成实现与文档（中英文设计文档、README、CHANGELOG），在独立 worktree 分支 `feat/risk-levels` 上开发，
  避开主工作区另一会话未提交的 `WatchJobsPerRepo` 改动。
