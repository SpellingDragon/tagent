## ADDED Requirements

### Requirement: 治理裁决、交付裁决与事后观测单一 Material 管线收口 [C4] [C5]

`api/plugin` 的插件扩展职责（含工具调用治理裁决 `PortCallRuling`、交付前裁决 `PortDeliveryRuling` 及事后观测 `PortPostCommitObserve`）SHALL 全量经 `Instance` 的 `Material` 端口闭表声明并由 `Pipeline` 统一分派执行；零消费的 `ObservationSource`、重复签名的 `ObservationSink`/`Observer` 及宿主旁路选项 `WithPolicy`/`WithDeliveryRuler`/`WithObserver` MUST 物理移除。

#### Scenario: Pipeline 统一执行治理与交付裁决且拒绝已移除观测源

- **WHEN** 向 `NewFlow` 传入声明 `PortCallRuling` 与 `PortDeliveryRuling` 的插件实例并执行裁决，或尝试声明非法策略组合
- **THEN** `Pipeline` 按声明顺序执行治理与交付裁决（失败按 `FailureFailClosed` 闭锁），非法策略在 `NewFlow` 具名拒绝且 `ObservationSource` 不再存在（`TestPipelineConsumesGovernorAndDeliveryRulerViaMaterial`、`TestNewFlowRefusesRemovedObservationSourceAndInvalidDeliveryRuling`）

#### Scenario: 公共 Boot 仅经 WithPlugins 单轨生效且旁路彻底清零

- **WHEN** 通过 `assembly.Boot` 仅使用 `WithPlugins` 挂载治理、交付裁决与观测插件驱动真实回合
- **THEN** 调用拦截、交付放行/闭锁与提交后观测均由单轨管线完成，公开反射面中不再存在旧旁路函数与平行观测接口（`TestBootRoutesGovernanceDeliveryAndObservationSolelyViaMaterial`、`TestBootRefusesBypassAndFailingDeliveryRulerClosesFailClosed`）
