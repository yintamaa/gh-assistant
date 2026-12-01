# Agent instructions

## 协作入口

首次进入仓库或继续旧任务时，按以下顺序恢复上下文：

1. 读取 `AGENTS.md`，确认仓库级长期规则。
2. 读取 `tasks/TASKLIST.md`，定位与当前请求匹配的任务。
3. 读取对应 `tasks/context/<TASK_ID>.md`。
4. 按需读取 `docs/knowledge/README.md` 及相关知识文档；设计以 `docs/design.md` 为准。
5. 再进入代码、配置、测试文件。

用户提到“我们的任务”“上次那个”“继续”，或请求有歧义时，先看 `tasks/TASKLIST.md`
中 `in_progress` 的任务，再判断用户指的是什么。

开始一项跨会话的任务（设计讨论、多步实现、迁移）时，先在 `tasks/TASKLIST.md` 登记并建立
任务上下文；发生有意义的推进后，同一轮写回。长期稳定事实按 `docs/knowledge/README.md`
的维护规则提炼进知识库。

## 仓库约定

- Go 只用标准库；控制台是内嵌的原生 JavaScript 和单个样式表，构建时不用 Node。
- 文档中英文两份（`README.md` / `README.zh-CN.md`，`docs/design.md` / `docs/design.zh-CN.md`），修改时同步。
- 用户可见的变化写进 `CHANGELOG.md` 的 `[Unreleased]`。
- 改控制台界面后，在约 1100 / 1280 / 1440 三种宽度下截图核对再交付。
