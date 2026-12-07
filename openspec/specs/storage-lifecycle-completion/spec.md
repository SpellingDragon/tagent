# storage-lifecycle-completion Specification

> **勘误（2026-11-19 契约同步核验）**：本规范原「L1→L2 自动调度」「L2→L3 自动调度」「墓碑过滤」「TTL 按真实事件时间戳」四条条款要求的压实器、墓碑集与生命周期管理器在 Go 树零定义，其分层次压实与 TTL 淘汰机制已整体退役；移除与改写的裁定记录在本域 `08-fact-retirement` 的规格增量里。保留保护条款按该增量重写为「两条保护语义各由唯一活载体承接」。

## Purpose

本规范定义 storage-lifecycle-completion 能力：已提交事实的保护与回收边界——任何路径不得物理销毁已提交事实、已提交事实按身份恒可读、未结义务与原文过期两条保护语义各由唯一活载体承接，以及能力诚实落在打开档位的声明上（fail-closed）。

## Requirements

### Requirement: 保留保护与回收协调

**任何路径 MUST NOT 物理销毁已提交事实**：TTL 扫描、容量淘汰、墓碑标记与物理回收 MUST NOT 作为运行期销毁路径存在——只拒销毁，不得以「先标墓碑、压实再删」的形态复活。删除陈述（墓碑）只 SHALL 记录删除可见性，使按身份读区分「从未写」与「已删除」；MUST NOT 成为物理回收依据，也 MUST NOT 引出删除唯一可读字节的调用点。会话 WAL 替换时被移出活动 WAL 的原文不属事实销毁：它在该会话的历史日志里按身份仍可定位读取。

**已提交事实的可读性 SHALL NOT 因任何有界化手段下降**：按身份读一条已提交事实 SHALL 恒可定位读取（活动 WAL 直读，或经该会话历史日志的定位读），返回其原字节与原索引位置，SHALL NOT 答 missing；任何路径 MUST NOT 删除、覆盖或改写已提交事实。保留量 SHALL 按该会话的有效事件、消费者状态与增量计量（口径见 `hot-log-bounds`），历史日志 SHALL 只追加；两类增长 MUST NOT 合成一个有界承诺，MUST NOT 把历史日志增长读成活动 WAL 达标。

**两条保护语义 SHALL 各由唯一活载体承接，MUST NOT 另立第二层**：未结投递义务的结算事实 SHALL 由交付账户的未结义务承接——义务未结即由该会话的交付切片与其 `RequiredFacts` 陈述，结清即不再陈述，重启按链与 checkpoint 切片重建，已结义务 MUST NOT 重新被陈述；原文过期 SHALL 由原文仓按召回窗口判定，窗口外的读取 SHALL 具名拒绝。MUST NOT 引入与这两条载体并行的保留登记（如按义务身份另设的 pin 集合）、守卫计数或生命周期执行器，也 MUST NOT 留成「已定义、零调用、语义与现行判据冲突」的第三态。

**能力诚实 SHALL 落在打开档位的声明上（fail-closed）**：不承诺跨进程恢复的档位 SHALL 自报不持久，装配面 SHALL 具名告警；MUST NOT 把「无保护／无恢复面」当作成功，MUST NOT 伪造保护或恢复已生效。

#### Scenario: 已提交事实按身份恒可定位读取

- **WHEN** 按身份读一条已提交事实
- **THEN** 以同一身份读取 SHALL 恒可定位读取：返回原字节与原索引位置，MUST NOT 答复 missing
- **AND** 正文读不出时 SHALL 具名拒绝（`ErrSegmentBodyMissing`），MUST NOT 静默丢事实

#### Scenario: 销毁路径不存在

- **WHEN** 审查提交后事实的任何后台动作（折叠、压缩、装配、开档）
- **THEN** 每个动作 SHALL NOT 销毁已提交事实；WAL 替换 MUST NOT 在历史确认之前删除活动副本，也 MUST NOT 删除历史日志里唯一可读的份，其它动作不得删除、覆盖或改写事实字节
- **AND** MUST NOT 存在以 TTL 到期、容量超限或墓碑清理为条件的物理销毁调用点

#### Scenario: 未结义务的结算事实不被移出活动 WAL

- **WHEN** 一条投递义务仍处未结（owed/held）状态
- **THEN** 其结算事实 SHALL 因交付账户的未结义务留在该会话活动 WAL 内，WAL 替换 MUST NOT 把它移出
- **AND** 义务结清后 SHALL 不再被陈述，该事实从此按普通有效事件老化

#### Scenario: 重启后按切片重建未结义务

- **WHEN** 进程重启
- **THEN** 未结义务 SHALL 按链上结算事实与 checkpoint 切片重建
- **AND** 已结义务 MUST NOT 重新被陈述

#### Scenario: 原文窗口外具名拒绝

- **WHEN** 一条原文的引用全部落在其召回窗口之外
- **THEN** 读取 SHALL 具名 `RecallExpired`／`ErrOriginalExpired`，MUST NOT 答复空召回或伪造命中

#### Scenario: 不承诺恢复的档位自报不持久

- **WHEN** 打开一个不承诺跨进程恢复的存储档位
- **THEN** 其 `StoreCapabilities.Durable` SHALL 为 false，装配面 SHALL 具名告警，MUST NOT 当作已具备恢复面

#### Scenario: 已移除的保护机制不得以零调用形态复活

- **WHEN** 审查 storage lifecycle 面
- **THEN** 生命周期、保留租约与内存守卫三个构造 SHALL 全部不存在（无定义、无引用），MUST NOT 以「在册未接线」形态重新引入
- **AND** 新增保护能力 SHALL 先具名它并入的那一条现行判据，MUST NOT 另立第二真相

#### Scenario: WAL 替换不构成销毁

- **WHEN** 会话到达 checkpoint 切点，被移出的记录写进该会话的历史日志并从活动 WAL 收走
- **THEN** 该记录 SHALL 仍按身份返回原字节与原提交序，替换只移字节不改可见性
- **AND** 历史日志增长 SHALL 记作已声明成本，活动 WAL 保留量按该会话有效工作计量，MUST NOT 报成「总增长有界」
