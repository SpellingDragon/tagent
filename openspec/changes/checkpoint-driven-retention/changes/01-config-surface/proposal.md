# 01 配置、折叠与绑定（config-surface）

父变更依赖 checkpoint-driven-retention：[../../proposal.md](../../proposal.md)

## 边界与依赖

- 依赖：02.200 症状锚重红；无其他域产物。叶级：01.102 依赖 01.101；01.104 依赖 01.101 与 01.102（αᶜ 依赖预算门删除），排在 01.103 之前；01.103 依赖 01.102。
- 被依赖：02.202（binding 即时刷新与完整地址折叠链；依赖 01.101 与 01.103，01.104 经 01.103 前的串行次序传递）、02.201（提交函数调用方）、02.203（`StorageConfig` 字段与 `OpenTier` 门）、03.301（登记表键）、03.302（schema 与 P1–P7 变异的 evidence_ref；P0 与 P8 已由 01.104 落定；spec hygiene 基线由 03.303 处理）、03.303（规格承诺）。
- 接口：01.101 从 `AgentSpec` 删 `ReplayWindow`/`SummaryBudgetBytes`/`LongContextTokens`，从 storage tier 删 `HotLogMaxBytes`/`ArchiveMaxAge`，五个配置键统一在该叶删除；`FoldWindow.MaxTokens` 改名 `ContextWindow`；01.103 只删长上下文熔断机制与 `FuseLimits.LongContextTokens`，不再承担配置键删除；`SessionFolds` 改传完整 `event.Address` 并新增按地址的 `RequestCheckpoint`；live compress request 与 consumer pending 携带判定时 `FoldWindow` 快照；`BoundaryView` 删预算策略；binding 事实改走 `loop.CommitFactFor`；ledger 导出单一归档根 helper，落在引擎唯一开点 `OpenAtomicStore` 并由 `MemoryPlanOf` 与直写 `OpenTier` 共用。
- 禁止：不改 checkpoint 事实格式与 ledger 封段/搬迁；不改 provider 调用协议与 `max_tokens` 输出限；不碰治理/RL 捕获预算。

## Why

当前配置面同时存在回放窗、预算窗、摘要字节预算、长上下文熔断和归档字节预算。用户裁定删即不做控制，只保留 `context_window` 作为 session 上下文容量；配置变更必须通过 binding 事件消费后应用到存量会话。

## What

- 01.101 删五个键及全部消费者，归档根由 ledger 单一 helper 派生（引擎开点与 `OpenTier` 共用），`context_window` 必声明，摘要预算传递随字段级联删除。
- 01.102 删请求预算门及其只写不读的伴生结构。
- 01.103 只删长上下文熔断机制、`FuseLimits.LongContextTokens` 与挂审文档中的 `threshold`/`prompt_tokens`；配置键 `long_context_tokens` 已由 01.101 删除，`TestRemovedBudgetKeysAreUnknown` 的五例归 01.101，本叶最多保留为回归。
- 01.104 新增 run 级 `replay-window` 观察者，消费 `config_change(binding)` 即时刷新 scoped 会话窗口；更新 builtin 目录计数 7→8，事件变异 P0 改指仍存在的生产测试或门，并删除 P8（其锚已被 01.101 删除）。

## Scope

触碰集见 [../../ORCHESTRATION.md](../../ORCHESTRATION.md)。规格 delta：`request-budget-accounting`、`config-hot-reload`、`plugin-mounting`、`storm-fuse`。
