## MODIFIED Requirements

### Requirement: checkpoint 协调者按会话触发并写该会话的派生态

框架 SHALL 以完整 `(agent, session)` 为 checkpoint 的触发、切面、保留与恢复单位：折叠判定、折叠产物、显式会话管理和关闭只驱动所属会话的 WAL 与切片。任务/委派按 `Spec.Source` 归源，邮箱/交付按 `Target` 归义务，其他会话的状态、quiet 标记与序号不得混入。真实全局治理和配置可另有独立收尾，不得复制到各会话。

会话 checkpoint 的 `Key` SHALL 取其内容身份 `ID`，不得复用 agent 分区与槽位序号充当跨会话提交序。每会话的序号与水位只在该 WAL 内有效，恢复 SHALL 从自己的切片和增量重建，不触发 observation 副作用。`Run.Checkpoint` 只用于真实全局状态的管理，不得要求所有会话用一次全局快照才能恢复。

#### Scenario: 会话切面只写本会话状态 [C2] [C4] [C5]

- **WHEN** A 到达折叠或关闭切点而 B 尚有未完成工作
- **THEN** A 的 WAL 和切片只包含 A 的消费者状态，B 的文件与序号不变
- **AND** B 重启后按自己的切片与增量恢复，不触发送达、结算或冥想副作用（`TestSessionRecoveryKeepsUncheckpointedSibling`）

#### Scenario: 会话内序号不冒充全局提交序 [C13]

- **WHEN** 同一 agent 的两个会话各自产生序号相同的 checkpoint
- **THEN** 每个 checkpoint 以内容身份区分事实，不把分区槽位当作全局提交顺序
- **AND** 两份 checkpoint 互不冲突、互不覆盖，键为内容身份而非分区槽位，重开后各自陈述其所属会话（`TestSessionCheckpointKeysCarryContentIdentity`、`TestSiblingSessionsOfOneAgentFileDistinctCheckpoints`）

### Requirement: framework 与会话切面恢复所有权分离

会话 checkpoint SHALL 只承载完整 `(agent, session)` 地址所属的消费者状态，MUST NOT 设置全局恢复上界、截断其他会话或要求其他会话的 checkpoint 作为恢复前提。正常恢复 SHALL 从该会话自己的 WAL 装载切片与增量；无本会话 checkpoint 时按该会话的完整 WAL 重建，缺必需切片或原事件 SHALL 具名拒绝或受控重建，MUST NOT 按空态启动。真实全局的治理与配置恢复保持独立，不复制为会话切片。

#### Scenario: 没有全局 framework 切点也不截断旧会话 [C2] [C4]

- **WHEN** B 无切点且全部事实早于 A 的会话切点，进程异常退出
- **THEN** B 的投影、活动身份、未完输入与后续写 SHALL 完整恢复，A 的切点不约束 B 的范围
- **AND** 同一持久历史在遍历顺序变化时得到同一状态（`TestSessionRecoveryKeepsUncheckpointedSibling`）

#### Scenario: 必要状态缺失不按空态启动 [C5]

- **WHEN** 一个已收缩会话缺必要切片或其声明依赖的原事件
- **THEN** 启动 SHALL 具名拒绝或执行具名历史重建，不把残余事件当作完整历史（`TestSessionCheckpointWithoutRequiredStateIsRefused`）

### Requirement: 任务终态由 checkpoint 切片承载并有界恢复

任务/委派状态 SHALL 由任务管理方按 `Spec.Source` 归到来源会话切片，包含声明、revision、状态、幂等变更、已消费收据、结算轮尝试、具名拒绝和未结义务。三族 SHALL 显式陈述空集；未覆盖的任务按自身链兜底，不把缺键当无收据。恢复与在线提交使用同一派生规则，任务快照足以恢复时不重放工具动作，不以完整历史因果链代替切片。历史任务按身份读取；来源不完整或收据跨任务 SHALL 具名拒绝。

#### Scenario: 任务恢复不重放工具动作 [C4]

- **WHEN** 委派任务的工具动作已结束但义务未结，会话切片完整
- **THEN** 任务管理方恢复状态与义务，不重新执行工具动作
- **AND** 后续通知仍按其 `Target` 处理（`TestTasksRestoreFromTheirSourceSession`）

#### Scenario: 坏切片与缺来源具名失败

- **WHEN** 切片收据身份与其任务不符、来源不完整或尾段读被拒绝
- **THEN** 启动 SHALL 具名拒绝，SHALL NOT 静默丢收据或按空账启动

### Requirement: `Stateful` 收编消费者读态且不新增挂点

状态接缝 SHALL 同时承载消费者的派生读态：reducer 为该消费者的纯派生面，emitter 为该消费者的 observation 驱动者；同一事实的恢复重建 SHALL 走与运行期同一派生路径。既有 `sessionSnapshotter` 的返回 SHALL 包含切片 payload 与精确的 `RequiredFacts`，由持有者从自己已保存的状态给出；框架不得解析私有业务载荷，存储层不得另建通用 pin 或工作状态机。恢复完成前不得触发外部动作。

#### Scenario: 新消费者只注册切片即获得恢复 [C6]

- **WHEN** 一个新的派生消费者按接缝注册其 g(x) 与 snapshot/restore
- **THEN** 它 SHALL 经既有协调者获得切面与恢复，不新增挂点或端口
- **AND** 其声明的实际回读键进入会话材料，而不是另建保留登记

#### Scenario: 发送发生在恢复完成之后 [C5]

- **WHEN** 两个会话的切片各含待重试交付，交付切片已随宿主构建落地，而启动序列的未消费事件重放尚未返回
- **THEN** 完成点之前通道被请求的次数 SHALL 为零，完成点之后每个会话的同一交付身份恰好启动一个发送义务
- **AND** 义务落账后的终值仍是一，后续启动不再发送（`TestRecoveryCompletesBeforeDeliveryRetries`、`TestRecoveryResumesInterruptedRetry`）

### Requirement: 折叠链按完整地址确权

fact→fold/checkpoint 链路 SHALL 携带完整 `event.Address`。投影、压缩 source/product、gist、consumer pending、session snapshot、checkpoint owner/slice 与 notice 读面 SHALL 按完整地址确权。`CheckpointSession` 的 owner 和存储归属使用该地址，commit fence 与同 session 不同 agent 的提交互不误等。新会话 checkpoint 格式直接携带归属与读取依赖，不提供旧共享布局或旧 payload 的兼容归一化。

#### Scenario: 同 session 多 agent 各走自己的折叠链

- **WHEN** agent A 与 agent B 共享 session，各自持有不同的 scoped projection/window/model
- **THEN** B 的事实、notice、product、gist、pending 与 checkpoint SHALL 只使用 B 的地址和状态
- **AND** A 的维护不得改变 B 的 WAL（`TestSessionEventsLandInSeparateWALFiles`）

### Requirement: 空 Agent 投递只归一个确定会话 [C12]

空 Agent 的投递目标 SHALL 在声明进入交付账户的受理处按运行中已建立的完整会话地址归一化：候选恰为一个完整 `(agent, session)` 地址时才归一并写入该会话；多候选或无候选 SHALL 以既有的拒绝交付状态具名记录。MUST NOT 按 agent 字典序选择接收者，MUST NOT 将同一交付义务复制进多个 agent 的切片或 WAL。恢复完成后，同一交付身份至多启动一个发送义务。

#### Scenario: 共享 session 的两个 agent 不重复持有义务

- **WHEN** 一个空 Agent 的交付义务面对同 session 的两个已建立地址
- **THEN** 受理 SHALL 具名拒绝，两个会话的 checkpoint 都不陈述该义务
- **AND** 切片与恢复不得将该身份复制成两个发送义务（`TestUnscopedDeliveryUsesOneOwner`）

#### Scenario: 唯一候选归一到一个完整地址

- **WHEN** 一个空 Agent 的交付义务面对的 session 只有一个已建立地址
- **THEN** 该地址的 checkpoint SHALL 只陈述该义务一次，并写明完整的 agent
- **AND** 重启后恰好发送一次，后续启动不再发送（`TestUnscopedDeliveryUsesOneOwner`）

#### Scenario: 无候选不静默丢弃

- **WHEN** 一个空 Agent 的交付义务面对的 session 没有任何已建立地址
- **THEN** 受理 SHALL 具名拒绝，声明方的 checkpoint 不陈述该义务（`TestUnscopedDeliveryUsesOneOwner`）

## ADDED Requirements

### Requirement: 派生态按开放项计量且历史事实不销毁 [C6] [C8]

checkpoint 承载的派生态 SHALL 以开放项、必要读取依赖和覆盖范围表达，已结历史留在链上，不以完整历史复制进 checkpoint。活动 WAL 的收缩不得物理销毁历史原文；按身份读取仍应返回原字节与真实索引位置。缺片按消费者覆盖处理，缺历史文件与损坏不得折叠为不存在。

#### Scenario: 已结集合不进入 checkpoint

- **WHEN** 一个会话积累了大量已结交付或已答压缩判决
- **THEN** checkpoint SHALL 表达开放项与必要读取依赖，不随已结数量线性复制历史

#### Scenario: 历史仍可定位读取

- **WHEN** 有效事件离开活动 WAL 后按身份读取
- **THEN** 返回其原文字节与位置，缺失、损坏与确实不存在分别报告（`TestSessionHistoryReadPreservesFacts`）

## REMOVED Requirements

### Requirement: 派生态有界且不删除已提交事实

**Reason**: 共享封段、旧冷根迁移和按部署形态的“热层字节有界”承诺不再适用于会话 WAL。保留其中仍成立的开放项计量、历史原文和缺片/三态义务，并由新增条款唯一承载。

**Migration**: 新布局按会话有效事件与消费者状态实施，不做旧格式回退或冷根转换，用户自行清空旧共享数据。
