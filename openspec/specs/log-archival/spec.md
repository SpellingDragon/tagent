# log-archival Specification

> 02 域现行验收契约：会话 WAL 的有效事件、历史日志、WAL 替换、定位读与损坏拒绝。承诺 id、条件句与量名以本文件为准；[contracts/archive.md](../../changes/archive/2026-11-25-bounded-hot-log/changes/01-bounds-contract/contracts/archive.md) 是冻结的历史验收证据，不反向定义现行行为——其中段界、manifest 搬迁与热索引收缩的判据已由 `recovery-coverage-and-archive-costs` 的 REMOVED 条目下线。判据与成本口径在 01 域 `hot-log-bounds`，本文件只消费其定义。

## Purpose

会话 WAL 的历史面：有效事件由消费者实际读取决定；离开活动 WAL 的原文先可靠进入该会话的历史日志，再同步、原子改名并完成目录持久化，最后才收旧副本，任一失败保留最后良好副本；定位读三态不折叠，导航条目缺失或损坏按会话 WAL 的帧重建而不答缺席；删除陈述与损坏拒绝各有具名判据。稳态每会话一份活动 WAL 与一份追加式历史日志。

## Requirements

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

- **WHEN** 一个消费者（召回读面或恢复校验）读取一条引用，其正文已不在活动 WAL
- **THEN** 读取 SHALL 经同一定位读完成，MUST NOT 误报正文丢失（`TestSessionHistoryReadPreservesFacts`、`TestRecallReadsTheEventBodyWhenNoBlobIsStaged`）

### Requirement: 删除墓碑与损坏拒绝（02.209）

段/文件索引 SHALL 携带删除陈述，使按身份读区分「从未写」与「已删除」；热读遇删除陈述 SHALL 直接答不持有，MUST NOT 回落历史旧值；历史读按新到旧查找，遇最新删除陈述 SHALL 立即答不持有，MUST NOT 继续读更旧文件。后续写入 SHALL 覆盖删除陈述。帧长超过上限、归属冲突、索引与真实键集不符 SHALL 归具名损坏，MUST NOT 截断、跳过坏字节或以导航替代正文校验。

#### Scenario: 删除不复活

- **WHEN** 一个键先删除、其旧值随后离开活动 WAL
- **THEN** 按身份读该键 SHALL 答不持有，后续重新写入 SHALL 覆盖删除陈述并可读

#### Scenario: 超限帧与归属冲突 [C8]

- **WHEN** 帧长超过上限，或文件索引与真实键集、会话归属不符
- **THEN** 打开或读取 SHALL 具名拒绝（`TestSessionWALRejectsOtherSessionFact`、`TestSessionHistoryMissingAndCorruptAreDistinct`）
- **AND** MUST NOT 以另一会话的内容替代或继续服务损坏历史

### Requirement: 历史日志中间损坏零截断与流式定点读 [C1] [C2]

会话范围打开时 SHALL 仅通过元数据检查确认历史日志文件是否存在而不读取文件内容；历史定位与按身份读取 SHALL 通过流式帧偏移索引与定点区间读取获取目标记录而不驻留整份历史文件字节；当历史日志存在帧校验损坏时，系统 MUST 保持磁盘原始字节不变并具名返回归档损坏错误，仅在前缀帧全部完好且末尾残留未完成短尾并持有写权时方可截断短尾。

#### Scenario: 中间帧损坏保留原字节并具名拒绝

- **WHEN** 某会话 `history.log` 中间帧发生字节翻转且其后仍存完好帧，随后通过 `OpenTier` 或按身份读取触及该会话历史
- **THEN** 调用 MUST 返回包装 `ErrArchiveCorrupt` 的错误，且磁盘上 `history.log` 的文件大小与全部原始字节保持不变（`TestHistoryMiddleCorruptionPreservesBytesAndRefuses`）

#### Scenario: 范围打开零读历史且点读定点读取

- **WHEN** 打开已存在 `history.log` 的会话范围并执行单条历史事件按身份点读
- **THEN** 打开范围阶段对 `history.log` 的内容读取字节数为 0，点读仅按帧偏移读取目标帧而不驻留整份历史文件切片（`TestHistoryOpenReadsZeroBytesAndStreamsPointRead`）
