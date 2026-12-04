## MODIFIED Requirements

### Requirement: 压缩窗口由三字段界定

压缩参数 SHALL 由 `FoldWindow` 的 `ContextWindow`、`CompressThreshold`、`KeepRecentTasks` 三字段界定；`ContextWindow` SHALL 取自 agent 声明的 `context_window`（agent 可见的 session 上下文大小）；`VolumeThresholdBytes` SHALL 按 `ContextWindow × BudgetCharsPerToken × CompressThreshold` 派生折叠触发的渲染字节阈值，`CompressThreshold` 非法或未设置 SHALL 读配置默认值。`KeepRecentTasks` 未设置 SHALL 读配置默认值。摘要正文的字节上界 SHALL NOT 作为压缩配置存在。卡片字段 MUST NOT 再作为压缩配置存在。

#### Scenario: 阈值按窗口派生

- **GIVEN** 一个正的 `ContextWindow` 与配置默认的 `CompressThreshold`
- **WHEN** 读取折叠窗口的阈值
- **THEN** `VolumeThresholdBytes` SHALL 等于按预算字符/令牌比换算后的窗口份额，而不是固定的卡片预算

#### Scenario: 显式窗口优先

- **GIVEN** 显式设置一个正的 `KeepRecentTasks` 与正的 `ContextWindow`
- **WHEN** 规划折叠
- **THEN** SHALL 使用显式保留窗口，而不是配置默认值

### Requirement: 老带段整段折叠为一条历史综述

已携带更早一次折叠产物的段（老带）SHALL 整段离开时间线，并合并为一条 `history_summary` 产物置于投影首位。综述正文 SHALL 以机械有界读法为底：逐条保留被折条目的类型与摘要读法，并服从投影映射的行截断。会话 agent 持有模型时，压缩消费插件 SHALL 以模型产出的有界语义综述取代该机械正文；无模型、请求失败或答空 SHALL 保留机械正文并记一行可检索告警，MUST NOT 提交空正文、MUST NOT 阻塞折叠。既有历史综述 SHALL 原样并入，MUST NOT 重复嵌套或丢失其正文。被折叠的原始事件 SHALL 仍留在事实链，可经 `[evt_key]` 票据召回。

#### Scenario: 老带段折成一条历史综述

- **GIVEN** 历史含多个已闭合段，其中若干已携带更早一次折叠的产物，容量超过阈值
- **WHEN** 执行折叠
- **THEN** 这些老带段 SHALL 全部离开时间线，合并为投影首位的一条 `history_summary`
- **AND** 综述正文 SHALL 含这些段的类型 + 摘要读法，最新段仍保留输入、段折叠产物与 `agent_output`

#### Scenario: 老带段并入同一综述

- **GIVEN** 多个老带段在同一个 keepRecent 窗口内
- **WHEN** 执行折叠
- **THEN** 这些老带段 SHALL 一起并入同一条综述，MUST NOT 产生第二条综述

#### Scenario: 被折原文仍可召回

- **GIVEN** 老带段已折叠为历史综述
- **WHEN** 以 `[evt_key]` 票据 recall 或 GetEvent 读取原文
- **THEN** 原始事件 SHALL 仍可按身份取回

#### Scenario: 综述正文由模型产出

- **GIVEN** 会话 agent 持有模型，老带材料折为一条 `history_summary`
- **WHEN** 压缩消费插件执行该判定
- **THEN** 落链 `compress.product` 的正文 SHALL 是模型产出的语义综述，并受投影映射行截断

#### Scenario: 中带段的过程细节不并入综述

- **GIVEN** 历史含一个已离开近期窗口、尚未被折叠过的段与一个已携带折叠产物的段
- **WHEN** 执行折叠
- **THEN** 前者 SHALL 折为一条段折叠产物留在时间线，MUST NOT 并入历史综述
- **AND** 后者 SHALL 并入历史综述

#### Scenario: 无模型或答空保留机械正文并告警

- **GIVEN** 会话 agent 不持有模型，或摘要请求失败、终态非完成、答空
- **WHEN** 压缩消费插件执行该判定
- **THEN** 综述正文 SHALL 保留机械有界形式并记录可检索告警，MUST NOT 提交空正文
