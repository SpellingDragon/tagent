## ADDED Requirements

### Requirement: 存储纯化与尾部动态上下文联合症状锚

系统 SHALL 提供经公共宿主启动入口驱动的端到端症状验证，在同一次生命周期内同时断言：冷启动不打开静态休眠会话热日志与历史日志、活跃会话写入与未答尾扫描不受中间损坏兄弟历史日志波及且损坏文件原字节不截断、系统提示词与技能热变更不改变模型请求前部的历史会话前缀而与未结任务状态及插件环境块一并落在请求尾部动态系统消息中、已下线的配置与插件兼容面在公开契约中彻底缺席。

#### Scenario: 公共宿主入口全链路直译症状联合通过且故障隔离

- **WHEN** 经 `Boot` 启动携带多个休眠兄弟会话（含中间帧损坏的兄弟 `history.log`）、`EnvironmentInject` 插件与异步任务的宿主，连续执行多轮对话并热修改提示词文件
- **THEN** 冷启动对休眠会话零读取、活跃会话正常推进且历史前缀字节跨提示词热更保持不变、尾部动态消息完整包含提示词与可用插件清单与未结任务及插件环境块，而直接读取损坏兄弟历史具名返回 `ErrArchiveCorrupt` 且原文件字节未变（`TestEndToEndStorageIsolationLazyBootAndTailDynamicContext`、`TestEndToEndCorruptSiblingAndFailingInjectStayContained`、`TestPublicContractSurfaceAndGatesStayAligned`、`TestRemovedCompatFacesStayAbsentAcrossSurface`）
