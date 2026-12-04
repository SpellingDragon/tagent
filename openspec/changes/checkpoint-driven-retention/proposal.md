# Proposal: checkpoint-driven-retention

## Why

当前“保留多少历史”由五个配置键、两个 checkpoint 节奏常量、字节热预算、请求预算门与长上下文熔断共同决定。它们各有独立旋钮和门，彼此不对齐：默认部署不归档，存量大 journal 会被首封超大段撑住，配置变更不刷新存量会话窗口，未折叠会话也按 64 条/30s 反复切 checkpoint。

用户已裁定：删掉这些控制，只保留 `context_window` 一个容量声明；checkpoint 只在折叠与关闭时产出；热卷只保留最新一个封段和 tail；归档默认开启，只能改路径；配置变更通过 binding 事件消费后应用到存量会话。

## What Changes

- 删除配置键：`replay_window`、`summary_budget_bytes`、`hot_log_max_bytes`、`archive_max_age`、`long_context_tokens`。
- 删除常量与机制：`CheckpointCommitInterval`、`CheckpointPeriod`、`CheckpointAfterFold` 及其 run 级 due、`commitFactNoCadence`、请求预算门、长上下文熔断、字节/年龄归档筛选。
- `context_window` 改为 agent 可见的 session 上下文大小：折叠阈值 = `context_window × compress_threshold`，装配上限 = `context_window`；不再是预算门。声明 `memory` tier 的 agent 必须声明它。
- checkpoint 生产自动触发只落会话级切面：折叠判定成立、折叠产物落链；进程关闭落一条 run 级收尾切面。framework 与会话切面的恢复所有权分离：framework lookup 只接受空 session，会话切面只恢复该 partition+session，绝不设置全局 `checkpointOffset`；无 framework cut 时全量索引回放。显式 `Run.CheckpointSession` 与 `Run.Checkpoint` 均为管理 API，不属于生产自动触发路径，也不得用于证明自动接线。
- fact→fold/checkpoint 链路按完整 `event.Address` 确权：source/product store、gist、consumer pending、session state snapshot、checkpoint owner/slice 与 notice 读面均按 agent+session 过滤；生产存储仍按 partition+session 隔离。live compress request 携带判定时 `FoldWindow` 快照进入 consumer pending，执行使用该快照；恢复时无快照的旧 judgment 按当前声明重判或跳过。
- checkpoint 批无条件封段；维护搬走除最新封段外全部封段；维护仍 pending 时不得返回 success：该批可返回 `ErrCommitUncertain`，pending 期间的后续普通 Commit 以具名 `ErrArchiveMaintenancePending` 拒绝，walk 结束后完成维护，重开按 manifest 收敛。
- `archive_root` 缺省 `<path>.archive`，由 ledger 单一 helper 派生，helper 落在引擎唯一开点 `OpenAtomicStore`，为 `MemoryPlanOf` 与直写 `OpenTier` 共用；显式值经 `Abs`/`Clean` 后等于 `path` 时两处均返回 `ErrArchiveConfig`。
- 新增 run 级插件 `replay-window`：`config_change(binding)` 经 `loop.CommitFactFor` 落链并跑 After pass，消费后即时刷新该 agent 名下存量会话的折叠窗口。
- 门禁做减法：保留三挂点、死生产者、race 聚合、严格解码；删除 `check_dod_coverage` 与 CI `archive-preflight` 及其全部消费者；`check_window_bounds` 改为冻结 allowlist + 形态门 + 反事实字段。

## Capabilities

### New Capabilities

无。

### Modified Capabilities

`request-budget-accounting`、`config-hot-reload`、`plugin-mounting`、`storm-fuse`、`task-skeleton-compression`、`compression-pipeline`、`session-checkpoint-material`、`hot-log-bounds`、`log-archival`、`code-documentation`、`orchestration`。

## Scope and baseline

- 代码基线：`ab894c51`。本轮不提交、不推送。
- 工作树既有的 `config-surface-normalization` 归档、四主规格转正与 `doc_budget.json` 属前置差异，已快照到 [acceptance/baseline/](acceptance/baseline/)；F1 对该快照对账，不计入本次漂移。
- 保留不变量：事实不可变、原子批、单写者、按身份跨档读取三态、manifest 权威、坏 checkpoint 拒 boot、scope/expiry 先于正文、三挂点动态拓展、运行与恢复同一 g(x)。
- 非目标：不改链格式、事实身份与已落链 checkpoint 的 JSON 键；不恢复退位/冷读；不碰外来未跟踪面；不读 `examples/wechat-bot/.wechat-config/data`。
