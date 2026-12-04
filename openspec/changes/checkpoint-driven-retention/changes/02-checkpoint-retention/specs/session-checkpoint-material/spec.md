## MODIFIED Requirements

### Requirement: checkpoint 协调者按会话触发并写该会话的派生态

框架 SHALL 以会话为 checkpoint 的触发与切面粒度：运行期间只按折叠相关事件请求会话级切面——折叠判定成立、折叠产物落链——进程关闭时另落一条 run 级收尾切面，陈述任务、邮箱等只按 run 快照的切片 [C2]。折叠产物落链 MUST NOT 请求 run 级切面；实现 MUST NOT 持有按提交计数或按时间周期触发 checkpoint 的常量、配置键或字段，MUST NOT 把每条已提交事实当作一次触发。会话级切面 SHALL 只写该会话各消费者此刻的派生读态，SHALL NOT 为另一会话的状态付出读取或落链成本，SHALL NOT 推进任务账户的 quiet 标记（该标记只随 run 级切面落，任务账户的尾段以它为界，会话级切面之后的任务键仍由尾段回放覆盖）。已落链的 checkpoint 事实 SHALL 保持既有一身份一不可变事实与内容寻址校验；新建 checkpoint SHALL 以分区加该分区槽位的双段键命名（`checkpoint:<partition>:<partitionSeq>`），两分区可站在同一槽位而键不撞，键 SHALL 随该分区槽位单调。恢复 SHALL 按 framework 与会话切面的所有权分离规则读取切面并只重跑对应尾部，MUST NOT 因恢复而重放 observation 副作用。显式 `Run.CheckpointSession` 与 `Run.Checkpoint` 均为管理 API，不属于生产自动触发路径，MUST NOT 用于证明自动接线。

#### Scenario: 会话级切面只写本会话状态且恢复只重跑本会话尾部

- **WHEN** 会话 A 到达其 checkpoint 触发条件而会话 B 无新事实；进程重启后读取到会话 A 的最近会话 checkpoint 且存在独立 framework cut
- **THEN** 落链的 checkpoint SHALL 只携带会话 A 的派生切片，读取与恢复成本 SHALL 不随会话 B 的历史增长
- **AND** 会话 A SHALL 从自己的会话切面之后重跑 g(x)，其他会话按各自切面或无切面规则恢复
- **AND** 该重建 SHALL 不触发送达、结算或冥想等 observation 副作用

#### Scenario: 折叠产物只落会话级切面

- **WHEN** 一次折叠产物落链
- **THEN** 该会话链上 SHALL 只多一条会话级 checkpoint，SHALL NOT 多出 run 级 checkpoint

#### Scenario: 不折叠不切

- **WHEN** 一个会话在 35 秒内持续提交事实，投影体积未达阈值，且进程未关闭
- **THEN** 该会话链上 SHALL NOT 出现新的 checkpoint 事实

#### Scenario: 显式管理切面不作自动证据

- **WHEN** 测试或运维显式调用 `Run.CheckpointSession` 或 `Run.Checkpoint`
- **THEN** 两次调用 SHALL 均只视为显式管理 API/filer 机制验证
- **AND** 任一调用 SHALL NOT 用于证明折叠或关闭已自动接线

#### Scenario: 节奏常量回潮被拒

- **WHEN** 产品代码出现以提交条数或时间间隔决定 checkpoint 时机的常量或字段
- **THEN** 对 Go 源码的节奏符号残留 grep SHALL 非零命中并使其验证命令失败

#### Scenario: 关闭仍落最后一条

- **WHEN** 进程在无任何折叠的情况下关闭
- **THEN** 关闭路径 SHALL 落一条 run 级 checkpoint，陈述关闭定点处的状态

## ADDED Requirements

### Requirement: 折叠判定成立即请求会话 checkpoint

`AgeFoldPlugin.ObserveCommit` 在折叠判定成立后、提交 compress.request 之前 SHALL 经 `SessionFolds.RequestCheckpoint` 发出该完整 `event.Address` 的 checkpoint 请求 [C9]。该请求是信号：filer 在安静点取切面，调用方 MUST NOT 同步等待切面，MUST NOT 在提交后的 After pass 内取切面。投影未达阈值时 MUST NOT 发请求。

#### Scenario: 达阈值即请求而低于阈值不请求

- **WHEN** 某会话投影体积达到 `context_window × compress_threshold`，而另一会话仍低于阈值
- **THEN** `ObserveCommit` SHALL 在提交 compress.request 之前把达阈值会话的该完整地址加入 checkpoint 请求集
- **AND** 对低于阈值的会话 MUST NOT 把该完整地址加入 checkpoint 请求集

#### Scenario: 切面时刻不承诺先于产物

- **WHEN** 折叠产物在 filer 取切面之前落链
- **THEN** 切面 SHALL 仍落在安静点，段边界包含该产物；恢复按序回放 SHALL 得到同一状态

### Requirement: framework 与会话切面恢复所有权分离

framework checkpoint lookup SHALL 显式要求 `Owner.SessionID` 为空，MUST NOT 只按 `TypeCheckpoint` 取类型最新值 [C14]。只有 framework cut SHALL 设置全局 `checkpointOffset/checkpointSlices` 并约束全局索引回放上界。会话 checkpoint SHALL 只恢复该 partition+session 的切片，MUST NOT 设置全局 `checkpointOffset`；`restoreSessionCheckpoints` SHALL 按 partition+session 去重与确定排序，同一 session 跨 partition 的切面 MUST NOT 互相覆盖。没有 framework cut 时，`bootIndexWalk` SHALL 全量索引回放，MUST NOT 拿任一会话 cut 当全局上界。

#### Scenario: framework lookup 忽略会话切面且不提升为全局上界

- **WHEN** 日志中最新 checkpoint 是会话 A 的会话级切面，而没有任何空 session 的 framework cut，且运行中先经历若干次折叠后崩溃
- **THEN** framework lookup SHALL 忽略这些会话级切面并回答无 framework cut；无 framework cut 时索引 SHALL 全量回放，启动 MUST NOT 把会话 A 的 offset 写成全局 offset（`TestFrameworkCheckpointDoesNotUseSessionCut`）
- **AND** 折叠后提交的任务键 SHALL 全部在场，任务切片不在会话切面中时任务账户 SHALL 整日志加载，MUST NOT 以空切片起算
- **AND** 恢复任意 partition+session 的会话 checkpoint SHALL 只 seat 本会话切片，全局 `checkpointOffset` SHALL 保持不变，除非同一恢复读取的是空 session 的 framework cut

#### Scenario: 两会话与同 session 两 agent 各恢复自己的切面

- **WHEN** 会话 A 有会话 checkpoint，会话 B 在切面前后均有事实，进程非正常关闭且无 framework cut；agent X 与 agent Y 共享同一 session 而分属不同 partition，各自持有自己的最新会话切面，进程非正常关闭后重开
- **THEN** 会话 A SHALL 从自己的会话切面恢复，会话 B SHALL 从全量索引回放，B 在 A 切面之前提交的事实 SHALL 仍在场，MUST NOT 被全局上界截掉（`TestTwoSessionsRecoverAcrossSessionCheckpoint`）
- **AND** agent X 与 agent Y 的 projection、inputs、compress 切片 SHALL 各自从自己的最新切面恢复，任一方 SHALL NOT 覆盖或顶替另一方的切面，恢复顺序 SHALL 按 partition 后 session 确定（`TestSharedSessionAgentsRestoreTheirOwnCheckpoints`）

### Requirement: 折叠链按完整地址确权

fact→fold/checkpoint 链路 SHALL 携带完整 `event.Address` [C15]。`SessionFolds.SessionOf` 与 `compressSessionSource.SessionOf` SHALL 返回完整地址，`ProjectionOf`、`FileCompressRequest`、`RequestCheckpoint`、`CompressionConsumer.Execute`、`compressProductStore.FileCompressProduct`/`HoldsCompressProduct`、`Run.fileCompressProduct`/`holdsCompressProduct`、`summaryGists.SummaryGist`、`StateRegistry.SnapshotSessionState` 与 `sessionSnapshotter` SHALL 收完整地址。notice 读面 SHALL 同按完整地址：`NoticeFeed` 的 `RequestChain` SHALL 携带完整 `Address`，loop 以 `inv.Address` 构造，`noticeProjection.NoticeBoundary`/`NoticesFrom` SHALL 按该地址解析 scoped 投影，MUST NOT 按裸 session 取 agent 序最小者的投影（notice 边界与 notice 事实是模型可见读面）。`CheckpointSession` 的 owner 与 partition SHALL 使用 `addr.AgentID`。`commitFence` 与 `CheckpointSession` 的安静点等待 SHALL 按完整地址，MUST NOT 因同 session 的另一 agent 在途提交而扩大。`projectionStateSlice`/`projectionSliceOf`、`inputsStateSlice`/`pendingInputsSliceOf`、`deliveryStateSlice`/`deliverySliceOf`、`compressStateSlice`/`compressSliceOf` SHALL 按完整地址过滤；compress consumer judgments/pending 与 compress checkpoint wire SHALL 按地址保存，`compressSliceSession` SHALL 增 `agent` 并保留 `session`，新 snapshot SHALL 写 agent。全部生产消费者迁移后 MUST NOT 保留 `agentOfSessionLocked`。

恢复旧 compress slice 缺 `agent` 时，SHALL 只从持久证据归属：会话 checkpoint 使用其 `Owner.AgentID`，framework checkpoint 使用同一 checkpoint 的 projection slice 中该 session 的 agent 映射。两种映射都 MUST 唯一且 session 一致；零个、多个或冲突时 SHALL 返回具名 `ErrCheckpointUnreadable` 并拒 boot，MUST NOT 猜最小 agent。归一化 SHALL 在 assembly 的 checkpoint 恢复路径、`StateRegistry.RestoreState` 之前完成，state 包 MUST NOT 解析 assembly 私有 wire。生产存储链 SHALL 继续以 partition+session 隔离；完整地址只用于进程内 projection、窗口、模型、请求、pending、snapshot 与 checkpoint 所有权，不得改变 checkpoint 外层 JSON 键、事实身份或链格式。

#### Scenario: 同 session 多 agent 各走自己的折叠链

- **WHEN** agent A 与 agent B 共享同一 session，各自持有不同 scoped projection/window/model，B 的 binding 热更已即时刷新 B 的窗口
- **THEN** B 的事实 SHALL 读取 B 的 projection/window，compress product 的 `Owner.AgentID` SHALL 为 B，gist SHALL 使用 B 的模型，session checkpoint 的 owner 与 projection/inputs/delivery/compress 切片 SHALL 只含 B
- **AND** B 的 notice 边界与 notice 事实 SHALL 读 B 的投影，MUST NOT 读 A 的投影（`TestNoticeBoundaryUsesTheFullAddress`）
- **AND** A 的窗口、product、gist、pending 与 checkpoint SHALL 不受影响（`TestSharedSessionAgentsFoldTheirOwnChains`）

#### Scenario: 完整地址不改变存储隔离与新 snapshot 写 agent

- **WHEN** 两个 agent 共享 session 并分别提交折叠请求与产物，其中为 agent B 的 session 写 compress checkpoint slice
- **THEN** 生产存储 SHALL 仍按 partition+session 寻址与读取，每个 `compressSliceSession` SHALL 同时写 `agent: B` 与既有 `session` 字段
- **AND** 进程内 pending、session snapshot 与 checkpoint 请求 SHALL 按完整地址区分
- **AND** checkpoint 外层 JSON 键、事实身份与链格式 SHALL 保持不变

#### Scenario: 旧 compress slice 从持久证据唯一归属时恢复

- **WHEN** 旧 compress slice 缺 `agent`，会话 checkpoint 的 `Owner.AgentID` 与 session 一致，或 framework checkpoint 的同块 projection slice 对该 session 给出唯一 agent
- **THEN** 恢复 SHALL 把该 slice 归属到这一完整地址（`TestCompressCheckpointRestoresLegacyAgentFromCheckpointOwner`、`TestCompressCheckpointRestoresLegacyAgentFromProjection`）

#### Scenario: 旧 compress slice 归属不明时拒 boot（含旧 framework 切面遇多 agent session）

- **WHEN** 旧 compress slice 缺 `agent` 且 checkpoint owner 不适用、projection 映射缺失/冲突/多义或 session 不一致；或旧 framework 切面在关闭时仍留有未执行的 compress judgment 而其引用的 session 由两个以上 agent 共享（旧写入方把共享 session 的折叠链归最小 agent，该归属只可从 projection slice 推出而非持久证据）
- **THEN** boot SHALL 以 `ErrCheckpointUnreadable` 具名拒绝，MUST NOT 按最小 agent 猜测；重开不收敛属预期（`TestCompressCheckpointRejectsAmbiguousLegacyAgent`，其用例矩阵含 framework 切面情形）
- **AND** 数据 SHALL 保留；处置 SHALL 为隔离该 checkpoint 后全量重放，MUST NOT 以最小 agent 规则自动归属
