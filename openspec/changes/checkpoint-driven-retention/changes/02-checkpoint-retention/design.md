# 02 设计：checkpoint 与热窗

## 取舍

| 决策 | 选择 | 理由 | 替代与未采用原因 |
|---|---|---|---|
| 运行期粒度 | 只会话级 | 用户概念只有一个会话 checkpoint；避免为另一会话付切面成本 | 保留 run 级折叠触发：一次折叠两条 checkpoint |
| 收尾粒度 | 进程关闭 run 级 | 任务、邮箱切片只按 run 快照 | 删除收尾：每次启动全日志加载 |
| 触发集 | 折叠判定、折叠产物、进程关闭 | 都是状态发生有意义变化的时刻 | 计数/时钟节奏：独立控制 |
| 恢复所有权 | framework cut 与 session cut 分离 | 会话切面不是全局索引上界 | 类型最新 checkpoint 当 framework：截掉另一会话 |
| 折叠身份 | 完整 `event.Address` 贯通 source/product/gist/pending/snapshot/checkpoint 与 notice 读面 | 同 session 多 agent 各有 projection、窗口、模型与请求链；notice 边界与 notice 事实属模型可见读面，按裸 session 取最小 agent 的投影即跨 agent 读取 | 按 session 取最小 agent：跨链折叠、跨 agent 读投影 |
| 判定与执行 | live request 携带 `FoldWindow` 快照 | 热更可在判定与执行之间换窗 | 执行时重读窗口：跨代执行 |
| 封段 | checkpoint 批无条件 | `checkpointCutOf(batch)` 已给出分区与序号 | 字节阈值把门：存量根卡住 |
| 维护完成 | pending 不报 success，后续 Commit 具名拒绝 | 热窗恒一封段只允许在维护完成后对调用方成立；`ErrCommitUncertain` 在装配侧归为不确定结果并终止回合，pending 是已知的可重试状态 | deferred 返回 success：热卷无界却称成功；后续 Commit 复用 `ErrCommitUncertain`：回合以误导文案失败 |
| 归档候选 | 除最新封段外全部 | 热窗恒一封段，无需代数旋钮 | N 代保留：新旋钮 |
| 摘要 | 不做字节控制 | 用户裁定；投影映射行仍截断 | 独立预算：概念债 |

## 恢复机理

framework 恢复查找 SHALL 显式要求 `Owner.SessionID` 为空；`newestCheckpointRef` 不得再只按 `TypeCheckpoint` 取类型最新值。只有 framework cut 可写全局 `checkpointOffset/checkpointSlices` 并驱动 `bootIndexWalk` 的全局上界。会话 checkpoint 只恢复该 partition+session 的切片，绝不设置全局 `checkpointOffset`；没有 framework cut 时 `bootIndexWalk` 全量索引回放，不能拿会话 cut 当全局上界。另一会话即使最后事实早于该会话 cut，也仍在 refs 中重放。

会话级切面不写 quiet 标记；任务切片不在其中时任务账户整日志加载。run 级收尾切面落盘时，任务账户由其切片加 quiet 标记后的尾段恢复。恢复不得重放 observation 副作用。显式 `Run.CheckpointSession` 与 `Run.Checkpoint` 均为管理 API，不是生产自动触发路径，均不得用于证明自动接线。

compress checkpoint wire 按完整地址保存，`compressSliceSession` 新增 `agent` 并保留 `session`，checkpoint 键、事实身份与链格式不变。`commitFence` 与 `CheckpointSession` 按完整地址等待；`restoreSessionCheckpoints` 按 partition+session 去重与确定排序。恢复旧 compress slice 缺 `agent` 时，只从持久证据归属：会话切面读 checkpoint `Owner.AgentID`；framework 切面读同一 checkpoint 的 projection slice 的 session→agent 映射。两种映射都必须唯一且 session 一致，否则返回具名 `ErrCheckpointUnreadable` 并拒 boot，禁止按最小 agent 猜测；归一化在 assembly 恢复路径、`StateRegistry.RestoreState` 之前完成。该拒绝的一个确定触发面：旧 framework 切面在关闭时仍留有未执行的 compress judgment，且该切面内被引用的 session 由 ≥2 个 agent 共享——旧写入方把共享 session 的折叠链全归最小 agent，但该归属只能从 projection slice 推出、不是持久证据，规格判为多义。运维口径：以 `ErrCheckpointUnreadable` 具名拒 boot 并保留数据，运维隔离该 checkpoint 后全量重放，不猜 agent；该情形列入 `TestCompressCheckpointRejectsAmbiguousLegacyAgent` 的用例矩阵，处置步骤由 03.303 记入 OPERATION 与回退文档。

## 锚

- 02.200：`TestSymptomAnchorDefaultDeploymentKeepsOneSealedInterval`、`TestSymptomAnchorNoFoldNoCheckpoint`；T1 删除手工 `CheckpointSession`，判据为切面覆盖：每个 fold 记录其 product 事实的 partition/seq，要求存在 owner 正确的会话切面且 cut offset ≥ 每个 fold 的 product 位置；同一 filer 唤醒内多个 fold 可共享一条 cut，累计计数不足以证明。再断言关闭前无 run 级切面、热窗与归档。
- 02.201：α⁺ `TestCheckpointFilerFilesOnlyOnRequest`；α⁻ `TestSymptomAnchorNoFoldNoCheckpoint`、`TestFrameworkCheckpointDoesNotUseSessionCut`；αᶜ `TestSessionCheckpointNamesTheChainWithoutEnteringIt`；恢复锚（新增）`TestTwoSessionsRecoverAcrossSessionCheckpoint`、`TestFoldProductFilesOnlyTheSessionCut`、`TestSharedSessionAgentsRestoreTheirOwnCheckpoints`（同 session 两 agent 两 partition 各恢复自己的最新切面，互不覆盖）。
- 02.202：α⁺ `TestFoldJudgmentRequestsSessionCheckpoint`；α⁻ `TestFoldBelowThresholdRequestsNoCheckpoint`（已预置；checkpoint 负断言读持久索引加 body，`SessionFacts` 排除 checkpoint，不得用 `sessionFactsOfType(TypeCheckpoint)` 恒零证明；无 tier 时使用真实 journal tier fixture，锚名不变）；αᶜ `TestFoldCriterionJudgesTheConversationNotTheReceipts`；新增 `TestSharedSessionAgentsFoldTheirOwnChains`（含 B 的 notice 边界与 notice 事实不读 A 投影）、`TestNoticeBoundaryUsesTheFullAddress`、`TestBindingChangeDuringFoldUsesOneWindowGeneration`、`TestRecoveredJudgmentUsesCurrentWindowOrIsSkipped`、`TestCompressCheckpointRestoresLegacyAgentFromCheckpointOwner`、`TestCompressCheckpointRestoresLegacyAgentFromProjection`、`TestCompressCheckpointRejectsAmbiguousLegacyAgent`（矩阵含旧 framework 切面遇多 agent session）。
- 02.203：α⁺ `TestCheckpointBatchSealsWithoutBudget`、`TestArchiveMovesAllButNewestSealedInterval`、`TestCommitCutDrivesArchiveAndShrink`；α⁻ `TestSealFailureKeepsCommittedValuePublished`、`TestCommitDuringPendingMaintenanceIsRejectedByName`（新增；具名 `ErrArchiveMaintenancePending`）；αᶜ `TestCutCommitMaintainsLiveJournal`；新增 `TestCheckpointCommitDoesNotReportSuccessWhileMaintenanceDeferred`，回归 `TestOrdinaryIndexedKeyDoesNotSealSegment`。
- 02.204：`TestExistingJournalSealsWholeAndMovesOnNextCheckpoint`、T1/T3 转绿、`TestArchivedRootWithoutDeclarationDoesNotServeArchivedKeys`；T1 以切面覆盖判据转绿（覆盖每个 fold 的 product），再断言热窗与归档。
