## ADDED Requirements

### Requirement: 有效事件由消费者读取决定 [C6]

会话 WAL SHALL 保留该会话的有效事件、消费者 checkpoint 及后续增量。有效事件是当前呈现、恢复或后续执行实际仍需读取的已提交事件，MUST NOT 按新旧、切点位置或“任务未完成”猜测。既有会话材料 SHALL 返回精确的 `RequiredFacts`；存储层 MUST NOT 解析私有切片或维护通用 pin 状态。快照已充分承接的任务历史不因任务仍开放而全部保留，未答输入及投影幸存者等真实回读依赖不得被静默移出。

#### Scenario: 未答输入保留而任务快照不钉住全史

- **WHEN** 一个会话同时有投影幸存者、未答输入和已有完整任务切片的旧任务
- **THEN** 前两者实际读取的事件 SHALL 保留，旧任务不以整条因果链冒充其快照
- **AND** 依赖缺失时不得完成无提示的 WAL 收缩（`TestSessionRetentionKeepsRequiredFacts`、`TestTaskCheckpointDoesNotPinWholeHistory`）

### Requirement: 历史确认后原子替换单会话 WAL [C7]

离开活动 WAL 的历史原文 SHALL 先可靠进入历史读面，再同步新 WAL，原子改名并完成目录持久化，最后才收旧活动副本。任一失败 SHALL 保留最后良好副本并允许重试，不得把已提交事实重复发布。历史日志追加的帧 SHALL 带校验；重开遇到截断或校验不符的尾帧 SHALL 截断到最后完整帧并具名报告，同一记录重复追加 SHALL 按事实身份幂等。稳态每会话 SHALL 只有一份活动 WAL 与一份历史日志；会话活动 WAL 的文件名 SHALL 为 `journal.log`，历史日志与框架范围 WAL 不使用该名；替换临时件不得按 checkpoint 次数累积为永久段文件。A 的替换不得读取或改写 B 的文件。

#### Scenario: 替换中途失败

- **WHEN** 提交结果无法命名，或历史确认、WAL 写入、同步、rename、目录同步中的任一步失败
- **THEN** 未能参与该提交的视图 SHALL 仍读到最后一良好副本中的事实，后续以同一身份重试不得增加事实或发送次数
- **AND** 旧活动副本不得在历史确认前删除（`TestSessionWALSwitchFailureKeepsOldFile`）

#### Scenario: 多次折叠仍是一份活动 WAL

- **WHEN** A 多次折叠、checkpoint 与替换，包括被新检查点取代的旧检查点需要移出的那次
- **THEN** A 的稳态文件集合 SHALL 为一份活动 WAL 与一份追加式历史日志，首次移出只创建该历史日志一次，此后任何 checkpoint 都不新增文件，移出的记录只追加进既有历史日志
- **AND** 临时件不成为每次 checkpoint 的永久段，重开后被取代的检查点仍可按身份读取（`TestSessionWALSwitchKeepsOneActiveFile`）

## MODIFIED Requirements

### Requirement: 定位读三态不折叠 [C2] [C7]

按身份读 SHALL 沿类型化会话/历史定位路径读取实际事实。失败语义 SHALL 分三态：所有相关存储都未陈述该键 SHALL 返回 `ErrOriginalMissing`；已陈述但文件或记录缺失 SHALL 返回 `ErrArchiveMissing`；字节、摘要、归属、索引或条目不符 SHALL 返回 `ErrArchiveCorrupt`。三态 MUST NOT 互相折叠，任一态 MUST NOT 被答成不存在。定位导航条目缺失或不可解析时 SHALL 按会话 WAL 的帧重建后回答，不得直接证明事实不存在；按需读取仍校验目标，正常恢复不预载全部历史。

#### Scenario: 三态各按其名

- **WHEN** 分别读一个从未写过的键、一个已陈述但文件缺失的键、一个字节或索引不符的键
- **THEN** 三态 SHALL 分别返回未陈述、缺失与损坏（`TestSessionHistoryReadPreservesFacts`、`TestSessionHistoryMissingAndCorruptAreDistinct`）
- **AND** 不得返回空正文或错误的不存在结论

#### Scenario: 导航损坏或缺失不答成不存在 [C8]

- **WHEN** 一条已提交事实的导航条目被改写为不可解析的字节、被撤下，或其窗口陈述被撤下
- **THEN** 按身份读取 SHALL 按会话 WAL 的帧重建后回答该事实
- **AND** MUST NOT 答成不持有且无错误（`TestSessionNavigationDamageIsNotAbsence`）

#### Scenario: 工具链引用校验跨活动与历史

- **WHEN** 恢复工具校验一条引用，其正文已不在活动 WAL
- **THEN** 校验 SHALL 经同一定位读完成，MUST NOT 误报正文丢失

### Requirement: 删除墓碑与损坏拒绝（02.209）

段/文件索引 SHALL 携带删除陈述，使按身份读区分「从未写」与「已删除」；热读遇删除陈述 SHALL 直接答不持有，MUST NOT 回落历史旧值；历史读按新到旧查找，遇最新删除陈述 SHALL 立即答不持有，MUST NOT 继续读更旧文件。后续写入 SHALL 覆盖删除陈述。帧长超过上限、归属冲突、索引与真实键集不符 SHALL 归具名损坏，MUST NOT 截断、跳过坏字节或以导航替代正文校验。

#### Scenario: 删除不复活

- **WHEN** 一个键先删除、其旧值随后离开活动 WAL
- **THEN** 按身份读该键 SHALL 答不持有，后续重新写入 SHALL 覆盖删除陈述并可读

#### Scenario: 超限帧与归属冲突 [C8]

- **WHEN** 帧长超过上限，或文件索引与真实键集、会话归属不符
- **THEN** 打开或读取 SHALL 具名拒绝（`TestSessionWALRejectsOtherSessionFact`、`TestSessionHistoryMissingAndCorruptAreDistinct`）
- **AND** MUST NOT 以另一会话的内容替代或继续服务损坏历史

## REMOVED Requirements

### Requirement: 段界只由 cut 推进且索引可重建 [C3]

**Reason**: 会话稳态单 WAL 取代共享封段模型；保留的确定性切点、派生索引重建及失败语义由会话切换与定位条款承接。

**Migration**: 只支持新会话布局，旧段由用户自行清空，不做段迁移。

### Requirement: 搬迁序、manifest 权威与目标协议 [C5]

**Reason**: 不再以全局 manifest 管理所有会话的历史段；类型化会话导航与会话 WAL 的写—同步—改名—目录同步协议替代它。

**Migration**: 新根不产生旧 manifest，旧根拒绝开启，不自动转换。

### Requirement: 恒热集合与热索引收缩 [C3]

**Reason**: 保留范围改为本会话有效事件，不再以倒数第二个 cut 决定哪些会话事件留在热层。

**Migration**: 由消费者材料的读取依赖决定保留集，原历史原文仍按身份读取。

### Requirement: 活体维护在 cut 后自行收敛（02.206）

**Reason**: 维护改为会话内 WAL 替换，不使用共享日志的迁段、热索引收缩和关闭重开整个根。

**Migration**: 生产提交进入会话安静点与会话文件切换；失败按本次会话的磁盘/内存/重试状态处理。

### Requirement: 搬迁与收缩有生产消费者（02.208）

**Reason**: 真实生产消费者保留，但其工作对象是单会话有效事件和 WAL，而非共享段搬迁。

**Migration**: 真实 `OpenTier`/`CommitFact` 与宿主路径作为唯一消费者入口，不保留测试专用搬迁通道。

### Requirement: 归档候选为除最新封段外全部

**Reason**: 没有按 checkpoint 递增的共享封段及“最新封段”概念，维护按实际有效事件和历史确认执行。

**Migration**: 新会话稳态一份 WAL，历史按身份可查，不按封段年龄筛选。
