# archival-read-paths Specification

> 03 域验收契约：消费面共用同一条身份定位读、缓存纪律、导出读面单契约与验收锚。三态错误与历史日志语义在 02 域 `log-archival`，保留与成本判据在 01 域 `hot-log-bounds`；本文件只消费，不复述。

## Purpose

历史事实的消费面：召回、追踪、历史查询、训练导出与全史回读共用同一条身份定位读（活动 WAL，必要时该会话历史日志）；历史来源不进活动 WAL 的驻留缓存，历史帧按文件代际解码一次；导出读面由携带上下文与错误的单一 reader 契约承担；验收锚钉死损坏与缺失三态、切换失败的最后良好副本与跨活动/历史的读取成本。

## Requirements

### Requirement: 消费面共用一条身份定位读 [C2]

`recall_get`、`recall_trace`、历史查询、训练导出与全史回读 SHALL 共用同一条身份定位读（活动 WAL，必要时该会话历史日志的帧）；MUST NOT 为跨代读另立第二读路径，MUST NOT 把历史原文复制进活动 WAL 形成第二真相。历史缺失与损坏 SHALL 沿调用链具名上返，MUST NOT 被折成本地「缺失」「关系错误」或空集。

trace 的父链在活动 WAL 未中时 SHALL 经统一身份读取事件正文以定位父关系，MUST NOT 只走活动 WAL 而宣布父缺失。

#### Scenario: 召回老键

- **WHEN** 目标事实已离开活动 WAL
- **THEN** `recall_get` SHALL 经定位读返回原字节与原提交序（`TestSessionHistoryReadPreservesFacts`）
- **AND** 历史缺失或损坏 SHALL 具名上返（`TestSessionHistoryMissingAndCorruptAreDistinct`）

#### Scenario: 父链跨活动与历史

- **WHEN** 一条追踪父关系所在事实已离开活动 WAL
- **THEN** 读取 SHALL 经统一身份读定位父关系，MUST NOT 报「父缺失」（`TestTierParentFallsBackToBodiesForMissingSession`）
- **AND** 历史损坏 SHALL 以损坏具名上返，MUST NOT 折成关系错误（`TestReadCorruptionNamedError`），且不得越出该会话（`TestParentLookupKeepsSessionIsolation`）

### Requirement: 历史来源不进活动 WAL 的驻留缓存

驻留缓存 SHALL 只缓存活动 WAL 的事实；历史帧的读缓存 SHALL 只服务它解码时的那一代文件，代际（写入、原地重写或改名）一变 SHALL 重读，MUST NOT 服务旧副本。历史定位读的缓存 SHALL 绑定历史文件的身份签名（大小与修改时间），签名变化 SHALL 强制重读；未变化时 SHALL 可复用，缓存丢失 SHALL 只降速不影响答案。

前缀读与全史枚举 SHALL 合并活动 WAL 与历史日志，使读取结果与是否跨代无关；缓存不得成为第二真相。

#### Scenario: 历史文件换代后不服务旧副本

- **WHEN** 历史文件在两个读之间被写入、原地重写或改名而签名变化
- **THEN** 读取 SHALL 重读该代帧并从新代回答（`TestSessionHistoryTailIsCutAndReported`）
- **AND** 活动 WAL 的驻留缓存 SHALL 不受影响

#### Scenario: 前缀读跨代一致

- **WHEN** 一次前缀读的区间跨越活动 WAL 与历史日志
- **THEN** 结果 SHALL 与全史枚举的顺序与字节一致（`TestHistoricalReadsAvoidUnrelatedHistory`）
- **AND** 历史来源 MUST NOT 进入活动 WAL 的驻留缓存

### Requirement: 导出读面单契约携带上下文与错误

训练导出的读面 SHALL 由单一 reader 契约承担：按会话读取已提交事实，签名 SHALL 携带上下文参数与错误返回。装配面 SHALL 提供持久化适配器：按会话枚举事实身份，正文只经统一身份读取出，错误 SHALL 原样上返。

全部消费者 SHALL 同批迁移到该契约，MUST NOT 并存无错误的旧签名或吞错适配器；取消与超时 SHALL 原样返回给调用方，MUST NOT 转写为「无事实」。该接口属未稳定公共面，破坏 SHALL 同批更新本仓消费者、示例与升级说明。

#### Scenario: 历史事实导出

- **WHEN** 导出一个含已离开活动 WAL 的事实
- **THEN** 导出 SHALL 经统一身份读逐字节还原样本（`TestExportReadsDurableEvidence`）
- **AND** 历史缺失或损坏 SHALL 原样上返，MUST NOT 产出部分样本

#### Scenario: 旧签名零残留

- **WHEN** 审计导出读面的签名与实现
- **THEN** 仓内 SHALL 只存在 `SessionFacts(ctx, addr) ([]event.Event, error)` 这一契约，消费者、示例与装配适配器全部迁移（`TestChainExporterPassesContextAndReaderError`）
- **AND** MUST NOT 保留吞掉错误的适配器或第二 reader 接口

### Requirement: 验收锚钉死损坏语义与切换成本 [C1] [C2] [C3] [C7]

有界验收 SHALL 包含：跨活动/历史的定位读成本锚（历史增长不改变固定答案的读数）、损坏与缺失三态负锚、WAL 替换中途失败保最后良好副本的结构负锚、checkpoint 切片恢复读取历史正文的读锚，以及常驻导航不随历史键数增长的探针。正常负载锚与安静点不可达锚 SHALL 成对保留，任一侧措辞越过其条件即与另一侧矛盾。

回退证据 SHALL 区分两件事：移除实现使成本锚复红（锚本身的红绿绑定，须两次入档）；以及旧共享根在此构建下被拒开、须由用户清空，见 `log-archival` 的「历史确认后原子替换单会话 WAL」与 `hot-log-bounds`。

#### Scenario: 回滚即红

- **WHEN** 完整移除会话 WAL 替换与历史日志实现后复跑成本锚
- **THEN** 成本锚 SHALL 红，修复后 SHALL 绿，两次证据同档（`TestSessionWALCostFollowsActiveWork`）
- **AND** 该红绿证据 MUST NOT 被读作「旧共享根可直接沿用」

#### Scenario: 损坏与缺失具名拒

- **WHEN** 该会话陈述了一条历史记录而其文件不在、帧校验不符、导航条目不可解析，或活动 WAL 的帧长超限
- **THEN** 引擎面 SHALL 具名拒绝（`TestSessionHistoryMissingAndCorruptAreDistinct`、`TestSessionNavigationDamageIsNotAbsence`）
- **AND** 工具入口 SHALL 以具名理由上返（`TestRecallCorruptionNotMissing`、`TestRecallGetPublicCorruption`），MUST NOT 返回空集或不存在

#### Scenario: 结构与恢复引用锚

- **WHEN** WAL 替换在同步、改名或目录同步途中失败，或 checkpoint 切片引用的正文已离开活动 WAL
- **THEN** 前者 SHALL 保留最后良好副本并允许同身份重试（`TestSessionWALSwitchFaultsKeepLastGoodWAL`、`TestSessionWALSwitchKeepsOneActiveFile`），后者 SHALL 经定位读逐字节读回（`TestCheckpointSliceReadsArchivedBodyByIdentity`）
- **AND** 四类成本读数 SHALL 按 `hot-log-bounds` 的口径同时入档
