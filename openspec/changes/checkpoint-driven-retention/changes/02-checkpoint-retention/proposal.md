# 02 checkpoint 与热窗（checkpoint-retention）

父变更依赖 checkpoint-driven-retention：[../../proposal.md](../../proposal.md)

## 边界与依赖

- 依赖：01.101（配置字段与 `FoldWindow`）、01.102（预算门删除）、01.103（长上下文熔断机制与 `FuseLimits` 字段；02.202 触碰 `runtime/agent/loop.go` 的 notice 读路径，经 01.103 前置与 01.102/01.103 串行）、01.104（binding 即时刷新，经 W2 串行次序传递）、02.202（完整地址折叠链、判定时快照与 `age_fold.go`/`facts_test.go` 调用方）。
- 被依赖：03.301（`checkpoint-cadence`/`checkpoint-period` 登记）、03.302（DoD/golden 与 P4 恢复变异）、03.303（checkpoint/归档规格与旧 framework 切面拒绝的运维口径）。
- 接口：删除 `CheckpointCommitInterval`/`CheckpointPeriod`/`CheckpointAfterFold`/`requestCheckpoint`/run 级 due；`commitFactChecked` 保留、`commitFactNoCadence` 删除；framework lookup 只接受空 session，会话切面按 partition+session 去重、确定排序恢复且不写全局 offset；`SessionFolds.SessionOf` 返回完整 `event.Address`，`ProjectionOf`、`FileCompressRequest`、`RequestCheckpoint`、`CompressionConsumer.Execute`、compress source/product store、`Run.fileCompressProduct`/`holdsCompressProduct`、`summaryGists.SummaryGist`、`StateRegistry.SnapshotSessionState`、四个 session slice 与 notice 读面（`NoticeFeed` 经携带完整 `Address` 的 `RequestChain`）均收完整地址；checkpoint owner/partition 使用 `addr.AgentID`，`commitFence` 按完整地址等待；compress consumer judgments/pending 与 checkpoint wire 按地址保存，`compressSliceSession` 增 `agent` 且保留 `session`；旧 compress slice 的 agent 归一化在 assembly 恢复路径、`StateRegistry.RestoreState` 之前完成；live request 携带 `FoldWindow` 快照；checkpoint 批无条件封段，维护 pending 时该批返回 `ErrCommitUncertain`、后续普通 Commit 以具名 `ErrArchiveMaintenancePending` 拒绝；归档候选为除最新封段外全部。
- 禁止：不改 checkpoint 键格式、事实身份、跨档读取三态与 manifest 权威；不改变生产存储的 partition+session 隔离；允许 session slice payload 新增 `agent` 字段，但不得改 checkpoint 外层 JSON 键、事实身份或链格式。旧 compress slice 缺 `agent` 时，会话切面从 checkpoint `Owner.AgentID` 归属，framework 切面只从同一 checkpoint 的 projection slice 的 session→agent 映射归属；两者都必须唯一且 session 一致，否则以具名 `ErrCheckpointUnreadable` 拒 boot，禁止猜最小 agent。

## Why

checkpoint 目前按 64 条/30s 与折叠产物双触发，热卷又按字节预算决定是否维护。用户裁定运行期只保留会话级 checkpoint，进程关闭落 run 级收尾；每个 checkpoint 批封段并搬走除最新外全部。

## What

- 02.200 重跑 T1/T3 症状锚红；T1 删除手工 checkpoint，判据为切面覆盖：每个 fold 记录其 product 事实位置，要求存在 owner 正确的会话切面且 cut offset 覆盖每个 fold 的 product；同一 filer 唤醒内多个 fold 可共享一条 cut。
- 02.202 折叠判定成立即按完整地址请求会话 checkpoint，并把完整 `event.Address` 贯通 source/product store、gist、consumer pending、session snapshot、checkpoint owner/slice、compress wire 与 notice 读面；live request 携带判定时 `FoldWindow` 快照。
- 02.201 删节奏、run 级折叠触发与重复提交函数，分离 framework/session 恢复所有权，会话切面按 partition+session 去重恢复；显式 `Run.CheckpointSession` 与 `Run.Checkpoint` 均为管理 API，不属于生产自动触发路径，不得用于证明自动接线。
- 02.203 checkpoint 批封段、维护完成才报 success（pending 期间后续 Commit 具名 `ErrArchiveMaintenancePending`）、归档候选无条件化、八个探针测试迁移。
- 02.204 T1/T3/T5 转绿。

## Scope

触碰集见 [../../ORCHESTRATION.md](../../ORCHESTRATION.md)。规格 delta：`session-checkpoint-material`、`hot-log-bounds`、`log-archival`。
