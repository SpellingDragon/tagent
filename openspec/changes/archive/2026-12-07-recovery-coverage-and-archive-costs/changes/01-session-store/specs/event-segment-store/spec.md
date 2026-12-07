## ADDED Requirements

### Requirement: 会话归属、物理隔离与原子提交 [C1] [C3] [C9]

完整 `(agent, session)` 会话的事实 SHALL 写入其独立活动 WAL；一个 WAL 中的事实 SHALL 与该会话的类型化归属一致。A 的提交、折叠、checkpoint 或维护 MUST NOT 修改 B 的事件文件。`Batch` 与读取范围 SHALL 显式传递只有会话与框架范围两个取值的类型化范围；nil 范围、不完整归属、跨会话批或文件归属冲突 SHALL 具名拒绝，MUST NOT 依据 opaque `EventID`、键前缀或当前入口会话猜测归属。单会话批 SHALL 保持一次屏障下的全批可见性；框架范围 SHALL 独立于会话文件，范围跟随恢复该事实的消费者。`CommitFact` SHALL 以 `OriginalRef.Owner` 提供归属，既有 `api/durable.FactLog.Put` SHALL 显式传递类型化范围，其全部实现和全部写入方同批迁移。会话的 `count/commitSeq` SHALL 仅在本会话 WAL 维护，不得继续以每批共享的 `store:seat` 充当全局计数或序号。只有 EventID 的定位 SHALL 由事实归属与位置增量派生，支持重复/冲突检查和按需身份读取，不得把 session→文件的映射误当作全局身份索引。

新引擎 SHALL 只接受声明的会话布局，识别到旧共享布局 SHALL 具名拒绝，MUST NOT 自动清空、迁移、双写或当作空根。

#### Scenario: A 的维护不改 B 的文件

- **WHEN** 同一 agent 的两个会话与另一 agent 复用同一 session 名的会话各提交事实，随后只有第一个会话折叠并写 checkpoint
- **THEN** 三个完整地址的事实 SHALL 位于不同文件，每个文件只陈述一个会话的事件，其他会话的文件内容不变
- **AND** 任一文件混入另一会话的事实 SHALL 具名拒绝（`TestSessionEventsLandInSeparateWALFiles`、`TestSessionWALRejectsOtherSessionFact`）

#### Scenario: 框架写入不进会话 WAL

- **WHEN** 会话提交事实后，配置链经同一 tier 的事实日志提交一条框架事实
- **THEN** 没有任何会话 WAL 含该框架事实，会话 WAL 的字节不因该写入改变
- **AND** 后续进程从框架范围读回该事实（`TestFrameworkWritesStayOutOfSessionWALs`）

#### Scenario: 全局消费者只读框架范围 [C14]

- **WHEN** 配置链、治理、关注度与审批账在启动时折叠各自的事实
- **THEN** 它们 SHALL 经绑定框架范围的读面读取，只读框架范围一份 WAL
- **AND** 读面退回遍历全部会话文件时 SHALL 被拒（`TestFrameworkReadsStayInTheirRange`）

#### Scenario: 跨会话批与旧布局被拒绝

- **WHEN** 一个提交批含不同会话事实，任务缺少完整 `Spec.Source`，或引擎遇到旧共享 journal
- **THEN** 操作 SHALL 具名拒绝且不发布部分状态
- **AND** 不得猜测归属、自动迁移或修改旧文件（`TestBatchRejectsCrossSessionOwner`、`TestSessionWALRejectsLegacyRoot`）

#### Scenario: 身份定位与会话序号各自成立 [C11]

- **WHEN** 两个会话写入事实并重启，随后仅按 EventID 读取其中一条
- **THEN** 定位 SHALL 找到其真实会话和原文，重复/冲突检查不扫描或误报另一会话
- **AND** 全局计数来自各会话计数汇总，不得读取每批共享 `store:seat` 的分叉值（`TestSessionIdentityRead`）

## MODIFIED Requirements

### Requirement: 后端不可变与隔离一致性

存储 SHALL 保持已提交事实不可变、分区查询隔离及返回对象隔离。事实提交入口 SHALL 以领域等价规则判断同一身份是否已存在，底层位置与字节完整性校验 SHALL 保全原有记录；不得把调用方重新编码的字节相等作为领域重复提交的额外条件。会话归属与文件位置改变 SHALL NOT 改变身份、原文字节、提交序、最新写/墓碑和授权范围；空授权仍返回空结果，不得默认全库。

一条事实的原文、引用、事件与必要位置索引 SHALL 在其所属会话的同一原子提交单元内保存。确定拒绝的提交 SHALL 不发布任何部分；新增成功 SHALL 只占一次事件编号与计数。提交结果不确定时 SHALL 保持不确定并通过可验证读取解决，SHALL NOT 假定零写入或回报确定成功。

事实提交结果 SHALL 按五种结局如实答复：新增、已存在、冲突、不确定，以及写前确定的拒绝（`FactRefused`）。领域等价的重复提交返回原事实与原位置，不写入或刷新既有内容；领域不等价的同身份提交具名拒绝（冲突）；引擎在写盘前即判定不承载该提交时 SHALL 答确定的拒绝，MUST NOT 答不确定。只有引擎无法命名其耐久结局时 SHALL 答不确定。该判定与实际写入间的隔离 SHALL 由真实写者验证。

#### Scenario: 一条事实一次提交

- **WHEN** 正式入口提交一条带独立原文的事实
- **THEN** 原文、引用及事件索引 SHALL 在所属会话同笔可见，重开后身份与原字节不变，计数只增加一次

#### Scenario: 确定拒绝不发布部分

- **WHEN** 引擎在部分物理写入后确认整笔提交未成立
- **THEN** 该批任何部分 SHALL 不成为已提交可读状态，且不能由下一次提交带入

#### Scenario: 领域等价但编码字节不同

- **WHEN** 正常重提交只改变领域等价规则允许忽略的时间或运行戳，而领域内容仍等价
- **THEN** 事实提交 SHALL 返回已存在的原事实与原位置，不重新编码并覆盖、不占号，也不把该差异判成内容冲突

#### Scenario: 同身份内容冲突

- **WHEN** 同一身份提交领域不等价的内容
- **THEN** SHALL 具名拒绝，原记录和计数保持不变

#### Scenario: 屏障结果不确定

- **WHEN** 引擎不能确定整批是否已持久化
- **THEN** SHALL 返回不确定，由受控重读确认是否已存在；不得以零写入断言掩盖已实际落盘的事实

#### Scenario: 写前确定的拒绝不答不确定

- **WHEN** 引擎在追加写盘之前就判定该批不承载
- **THEN** 提交 SHALL 答复确定的拒绝，MUST NOT 答复不确定
- **AND** 该批的任何键 SHALL 零落地，且答复与其他四类结局可区分

#### Scenario: 可变返回对象与分区隔离 [C11]

- **WHEN** 调用方修改返回对象或发起缺少规定分区过滤的查询
- **THEN** 原事实 SHALL 不被修改，查询 SHALL 遵守既有分区隔离约束，分文件不扩大可见范围（`TestSessionQueryPreservesAuthorization`）

## MODIFIED Requirements

### Requirement: 恢复能力经过包装层真实透传

内置后端及 engine／error-tracking 包装链 SHALL 递归核验并透传会话归属、原子提交、会话材料、定位导航及保留/替换所需能力。包装层 MUST NOT 以外层满足接口代替内层能力，也不得以普通读写存在作为恢复能力的弱回退。`api/durable.FactLog.Put` 的类型化范围、事件引用的 `Owner` 和会话材料的 `RequiredFacts` SHALL 原样透传，不新增另一套工作状态管理器。

持久恢复档启用时，缺少归属、保留或替换协调能力 MUST fail-closed：具名报告能力不完整并拒绝启动或禁止破坏性清理。非耐久档缺少恢复能力 SHALL 显式声明为 capability 缺失。重放成功 SHALL 把内层返回的 canonical fact 交给下游消费；重放错误 MUST 到达恢复 owner，不得由 mem_spill 另造重复条目。

每会话事件计数只在真实提交路径递增，判为已存在的重复提交不得递增；全局计数来自各会话计数汇总，MUST NOT 继续从每批共享 `store:seat` 读取可能分叉的值。派生 EventID 定位可重建，导航缺失或损坏不得被当成事实不存在。

#### Scenario: 持久恢复档缺协调能力 fail-closed

- **WHEN** 启用持久恢复档而内层包装链缺少归属、保留或替换协调能力
- **THEN** 系统 SHALL 具名报告能力不完整并拒绝启动或禁止破坏性清理，MUST NOT 以空操作降级

#### Scenario: 重放失败不被 mem_spill 兜底掩盖

- **WHEN** 重放调用失败
- **THEN** 错误 SHALL 到达恢复 owner（at-least-once 重试），MUST NOT 再落一份 mem_spill 兜底条目

#### Scenario: 计数、定位与重复冲突不随分文件分叉 [C11]

- **WHEN** 两会话分别提交并重开，随后仅按 EventID 读取、重复提交或提交同 ID 异文
- **THEN** 读取 SHALL 命中真实会话，重复不增计数，同 ID 异文具名冲突
- **AND** 全局计数来自会话计数汇总，不读取共享 `store:seat`（`TestSessionIdentityRead`）

## REMOVED Requirements

### Requirement: 未确认恢复材料的单属主 pin

**Reason**: 交付保留依赖由所属消费者在既有会话材料的 `RequiredFacts` 中陈述，另设 pin 集合会形成第二套保留登记。用户同时选择不兼容更新，不保留该持久/内存控制面。

**Migration**: 新会话布局直接使用切片读取依赖，旧共享根由用户自行清空；不提供 pin 到 `RequiredFacts` 的运行期转换或双写。
