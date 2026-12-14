# session-checkpoint-material Specification

## Purpose
统一框架恢复的事实源与插件材料声明：checkpoint 在运行期以完整 `(agent, session)` 为触发与切面粒度、进程关闭另落 run 级收尾切面，framework 与会话切面各按自己的所有权恢复，经状态接缝的同一条 g(x) 派生路径恢复（运行期增量与回放重建一致），派生态以开放项、必要读取依赖与覆盖范围表达而不删除已提交事实；插件面以统一 `Material` 契约把时机与失败语义声明为策略，六端口仍是插件声明与分派的活契约，只声明端口的面经兼容读法取得其材料。
## Requirements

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

会话 checkpoint SHALL 只承载完整 `(agent, session)` 地址所属的消费者状态，MUST NOT 设置全局恢复上界、截断其他会话或要求其他会话的 checkpoint 作为恢复前提。正常恢复 SHALL 从该会话自己的 WAL 装载切片与增量；无本会话 checkpoint 时按该会话的完整 WAL 重建，缺必需切片或原事件 SHALL 具名拒绝或受控重建，MUST NOT 按空态启动。真实全局的治理与配置恢复保持独立，不复制为会话切片。

#### Scenario: 没有全局 framework 切点也不截断旧会话 [C2] [C4]

- **WHEN** B 无切点且全部事实早于 A 的会话切点，进程异常退出
- **THEN** B 的投影、活动身份、未完输入与后续写 SHALL 完整恢复，A 的切点不约束 B 的范围
- **AND** 同一持久历史在遍历顺序变化时得到同一状态（`TestSessionRecoveryKeepsUncheckpointedSibling`）

#### Scenario: 必要状态缺失不按空态启动 [C5]

- **WHEN** 一个已收缩会话缺必要切片或其声明依赖的原事件
- **THEN** 启动 SHALL 具名拒绝或执行具名历史重建，不把残余事件当作完整历史（`TestSessionCheckpointWithoutRequiredStateIsRefused`）

### Requirement: 折叠链按完整地址确权

fact→fold/checkpoint 链路 SHALL 携带完整 `event.Address`。投影、压缩 source/product、gist、consumer pending、session snapshot、checkpoint owner/slice 与 notice 读面 SHALL 按完整地址确权。`CheckpointSession` 的 owner 和存储归属使用该地址，commit fence 与同 session 不同 agent 的提交互不误等。新会话 checkpoint 格式直接携带归属与读取依赖，不提供旧共享布局或旧 payload 的兼容归一化。

#### Scenario: 同 session 多 agent 各走自己的折叠链

- **WHEN** agent A 与 agent B 共享 session，各自持有不同的 scoped projection/window/model
- **THEN** B 的事实、notice、product、gist、pending 与 checkpoint SHALL 只使用 B 的地址和状态
- **AND** A 的维护不得改变 B 的 WAL（`TestSessionEventsLandInSeparateWALFiles`）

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

### Requirement: 任务终态由 checkpoint 切片承载并有界恢复

任务/委派状态 SHALL 由任务管理方按 `Spec.Source` 归到来源会话切片，包含声明、revision、状态、幂等变更、已消费收据、结算轮尝试、具名拒绝和未结义务。三族 SHALL 显式陈述空集；未覆盖的任务按自身链兜底，不把缺键当无收据。恢复与在线提交使用同一派生规则，任务快照足以恢复时不重放工具动作，不以完整历史因果链代替切片。历史任务按身份读取；来源不完整或收据跨任务 SHALL 具名拒绝。

#### Scenario: 任务恢复不重放工具动作 [C4]

- **WHEN** 委派任务的工具动作已结束但义务未结，会话切片完整
- **THEN** 任务管理方恢复状态与义务，不重新执行工具动作
- **AND** 后续通知仍按其 `Target` 处理（`TestTasksRestoreFromTheirSourceSession`）

#### Scenario: 坏切片与缺来源具名失败

- **WHEN** 切片收据身份与其任务不符、来源不完整或尾段读被拒绝
- **THEN** 启动 SHALL 具名拒绝，SHALL NOT 静默丢收据或按空账启动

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

### Requirement: governance 恢复读切片而非全流扫

governance 可恢复态 SHALL 作为框架 checkpoint 的注册切片承载（两流尾序号、审批簿与派生索引），经同一状态接缝注册、按名聚合，并在生产宿主接线，SHALL NOT 停在测试态。恢复 SHALL 读切片派生的尾序号与索引加切面后的尾回放，MUST NOT 全流扫事件账本，也 MUST NOT 全目录扫审批簿。治理事件键 SHALL 保持定长零填充使字典序等于操作序；尾序号 SHALL 取自切片续号，MUST NOT 静默重置致复用已写键；切片缺失或损坏 SHALL 具名拒绝 boot，SHALL NOT 按零值重置。审批态恢复 SHALL 与运行期一致：已结与过期请求不复活。治理事件链 SHALL 仍是语义真相与回放源，切片只是加速恢复的派生快照。

切片陈述 SHALL 限于**有效态**：两流尾序号、未结且未过期的审批请求、未终态的目标，以及「不复活」判定所必需的最小身份。已结的 denial 记录、已终态目标与已结审批证据 SHALL 视为历史：SHALL 留在链上按身份可查，MUST NOT 被切片全量复制；切片大小 SHALL 随有效工作规模计费，MUST NOT 随治理历史线性增长。任何清减 MUST NOT 删除、覆盖或改写已提交的治理事件。

审批有效期 SHALL 以链上事实携带的有效期为准，并在**读取时**判定：已过期请求 SHALL NOT 因恢复而复活；切片 MAY 不陈述已过期项，但「该请求已过期」SHALL 仍可按身份查到。恢复 MUST NOT 因已结审批证据而重放会改变判定结果的事实，除非该重放被证明幂等且不构成第二真相。

历史查询 SHALL 有具名边界：三个读入口在切片只陈述有效态之后，MUST NOT 静默返回「历史上没有」；窗口之外的查询 SHALL 按身份查链补齐或具名拒绝，二者择一由实现声明，且语义变更 SHALL 显式登记并同步其消费方。

#### Scenario: 生产接线非测试态

- **WHEN** 真实宿主 boot 装配 governance
- **THEN** governance SHALL 挂 ledger 与 goals 并经生产状态接缝把其切片注册到框架 checkpoint
- **AND** ledger 与 goals 的生产调用方 SHALL 至少一处，SHALL NOT 仅由测试或编译期断言持有

#### Scenario: 尾序号读切片非全流扫且续号不重置

- **WHEN** 在累积大量 governance 事件的存储上重启，重启后的 ledger 与 goals 续写下一条 governance 事件
- **THEN** 恢复 SHALL 读切片的尾序号与派生索引加切面后尾回放，SHALL NOT 经全流扫，恢复成本 SHALL 不随 governance 事件总数线性增长
- **AND** 尾序号 SHALL 取自切片并等于已存储最大值，事件键 SHALL 保持定长零填充，SHALL NOT 复用已写键
- **AND** 切片缺失或损坏 SHALL 具名拒绝 boot，MUST NOT 静默按零值重置致覆盖已提交事实

#### Scenario: 审批态恢复一致

- **WHEN** 宿主重启恢复审批簿
- **THEN** 审批态 SHALL 从 governance 切片派生恢复加尾回放，SHALL NOT 经全目录扫
- **AND** 恢复结果 SHALL 与运行期一致：已结请求不复活、过期请求不复活、attention 链对账不重不漏

#### Scenario: 切片随有效工作计费且有效态不被清减掉

- **WHEN** 相同有效工作（同一批未结审批与同一批未终态目标）在 denial 历史不断增长的存储上重复多代，且一条未过期 pending 审批或一个未终态目标因清减未被陈述
- **THEN** 切片字节与陈述条目 SHALL 随有效工作计费，MUST NOT 随已结 denial 记录、已终态目标与已结审批线性增长，该断言 SHALL 附分母（未结项数）以证明「平坦」不是「治理没长」的伪装
- **AND** 恢复后该调用 SHALL 仍被 park（或具名拒绝），SHALL NOT 因「切片里没有」而被静默放行
- **AND** 清减实现 MUST NOT 以时间阈值删除仍有效的请求

#### Scenario: 有效期跨重启

- **WHEN** 一条审批请求的有效期在进程停机期间过去
- **THEN** 重启后该请求 SHALL NOT 复活为可放行，SHALL NOT 因切片陈述了它而被重新判定为有效
- **AND** 「已过期」这一结论 SHALL 仍可按身份查到，MUST NOT 答「从未存在」

#### Scenario: 历史查询边界具名

- **WHEN** 一次查询落在切片窗口之外（要求超出窗口的 denial 记录或计数）
- **THEN** 实现 SHALL 按身份查链补齐或具名拒绝，MUST NOT 静默返回空集或窗口内条目
- **AND** 被约束的三个读入口 SHALL 是 `Query(limit)`／`Count()`／目标列表
- **AND** 该语义变更 SHALL 显式登记并同步其消费方，MUST NOT 以修改断言文案的方式通过

### Requirement: 插件 Material 声明以时机与失败语义为策略

插件面 SHALL 以统一 `Material` 契约声明它消费什么材料，并把时机（副作用前／提交后／读取时）与失败语义（拦截／保义务／上报欠账）作为声明中的策略表达。端口名 SHALL NOT 是语义的唯一载体；六端口 SHALL 仍是插件声明与分派所依据的活契约，按端口分派的行为 MUST NOT 因声明方式而改变。只声明端口而未声明材料的面 SHALL 仍按其端口取得材料与该端口的时机策略，该兼容读法 SHALL 作为公共契约的可选声明形态保留，MUST NOT 因生产面已全部声明材料而被删除；任一面 MUST NOT 因其走兼容读法而静默改变既有失败行为。

#### Scenario: 同一材料声明两种失败语义

- **WHEN** 两个面消费同一种材料并分别声明「保留义务」与「记缺口继续」
- **THEN** 分派 SHALL 按各自策略执行，SHALL NOT 由一个端口名推断失败语义

### Requirement: 派生态按开放项计量且历史事实不销毁 [C6] [C8]

checkpoint 承载的派生态 SHALL 以开放项、必要读取依赖和覆盖范围表达，已结历史留在链上，不以完整历史复制进 checkpoint。活动 WAL 的收缩不得物理销毁历史原文；按身份读取仍应返回原字节与真实索引位置。缺片按消费者覆盖处理，缺历史文件与损坏不得折叠为不存在。

#### Scenario: 已结集合不进入 checkpoint

- **WHEN** 一个会话积累了大量已结交付或已答压缩判决
- **THEN** checkpoint SHALL 表达开放项与必要读取依赖，不随已结数量线性复制历史

#### Scenario: 历史仍可定位读取

- **WHEN** 有效事件离开活动 WAL 后按身份读取
- **THEN** 返回其原文字节与位置，缺失、损坏与确实不存在分别报告（`TestSessionHistoryReadPreservesFacts`）

### Requirement: 插件实例契约单轨收敛至材料声明 [C5]

插件实例根接口 SHALL 仅由稳定名称与材料声明两项方法构成，管线装配与运行期分派 MUST 唯一读取实例声明的材料结构（读取端口、执行时机与失败策略），MUST NOT 保留端口兼容读法或默认回退推导。

#### Scenario: 实例接口不含旧端口方法且非法材料具名拒绝

- **WHEN** 检查 `plugin.Instance` 接口方法集并通过 `NewFlow` 装配全体内置与贡献插件或传入时机策略越界的材料声明
- **THEN** `plugin.Instance` 仅含 `Name` 与 `Material` 且全仓已挂载插件均无 `Port` 方法，非法材料声明被 `NewFlow` 具名拒绝（`TestInstanceContractConvergesOnSingleMaterialFace`、`TestNewFlowRefusesUndeclaredMaterialStrategies`、`TestAllMountedPluginsDeclareMaterialWithoutPortMethod`）

### Requirement: 治理裁决、交付裁决与事后观测单一 Material 管线收口 [C4] [C5]

`api/plugin` 的插件扩展职责（含工具调用治理裁决 `PortCallRuling`、交付前裁决 `PortDeliveryRuling` 及事后观测 `PortPostCommitObserve`）SHALL 全量经 `Instance` 的 `Material` 端口闭表声明并由 `Pipeline` 统一分派执行；零消费的 `ObservationSource`、重复签名的 `ObservationSink`/`Observer` 及宿主旁路选项 `WithPolicy`/`WithDeliveryRuler`/`WithObserver` MUST 物理移除。

#### Scenario: Pipeline 统一执行治理与交付裁决且拒绝已移除观测源

- **WHEN** 向 `NewFlow` 传入声明 `PortCallRuling` 与 `PortDeliveryRuling` 的插件实例并执行裁决，或尝试声明非法策略组合
- **THEN** `Pipeline` 按声明顺序执行治理与交付裁决（失败按 `FailureFailClosed` 闭锁），非法策略在 `NewFlow` 具名拒绝且 `ObservationSource` 不再存在（`TestPipelineConsumesGovernorAndDeliveryRulerViaMaterial`、`TestNewFlowRefusesRemovedObservationSourceAndInvalidDeliveryRuling`）

#### Scenario: 公共 Boot 仅经 WithPlugins 单轨生效且旁路彻底清零

- **WHEN** 通过 `assembly.Boot` 仅使用 `WithPlugins` 挂载治理、交付裁决与观测插件驱动真实回合
- **THEN** 调用拦截、交付放行/闭锁与提交后观测均由单轨管线完成，公开反射面中不再存在旧旁路函数与平行观测接口（`TestBootRoutesGovernanceDeliveryAndObservationSolelyViaMaterial`、`TestBootRefusesBypassAndFailingDeliveryRulerClosesFailClosed`）
