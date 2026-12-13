## ADDED Requirements

### Requirement: 组合根仅保留装配接线并将领域引擎下沉至内聚子包 [C10]

组合根包 SHALL 仅承担配置解析绑定、跨包依赖接线、生命周期启停与既有公共入口薄转发；年龄折叠与压缩协调、交付义务与结算账本、检查点与恢复协调三大领域引擎 MUST 下沉至独立注册的一方领域子包，各新建生产源文件行数 MUST 受结构上限约束，且下沉过程 MUST NOT 抬升概念预算棘轮上限或产生包依赖环。

#### Scenario: 三大子系统下沉后组合根显著瘦身且架构门禁全绿

- **WHEN** 完成压缩折叠、交付义务与检查点协调三大子包下沉并运行真实装配与架构概念门禁检查
- **THEN** `runtime/compress`、`runtime/delivery`、`runtime/checkpoint` 作为已登记一方包承载各自引擎实现，`assembly` 非测试生产代码较基线净减不少于 5500 行，新建产品 `.go` 文件均不超过 500 行，且架构策略、概念预算、持久真相与窗口边界门禁全部通过（`TestExtractedCompressionSubsystemPreservesAgeFoldAndGist`、`TestExtractedDeliverySubsystemPreservesHeldAndSettlementFlow`、`TestExtractedCheckpointSubsystemSlimsCompositionRootUnderRatchet`）
