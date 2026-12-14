## ADDED Requirements

### Requirement: 纯化后概念棘轮实质下调与五大症状公共入口联合闭锁 [C12] [C13]

五大架构纯化域收口后，`golden/runtime/architecture.json` 的 `exported_interfaces_max` SHALL 实质下调至既定收紧上限以内、`new_max` MUST NOT 超过既定概念预算上限，已退役钩子 MUST 从 `product_surface_baseline.json` 移除，且公共 `assembly.Boot` 入口端到端回归 SHALL 同时验证薄组合根单向依赖、单轨 `Material` 管线、亚线性查询与有界向量 LRU、主子同构回合执行及父目录 `fsync` 持久屏障。

#### Scenario: 概念棘轮与产品面基线净降且契约文档零漂移

- **WHEN** 运行概念预算、产品面、运行时架构与文档门禁并检查公开反射面
- **THEN** 棘轮下调生效且零 stale 豁免，已删除的旁路选项与平行观测接口在公开面完全缺席（`TestConceptAndSurfaceRatchetsTightenAfterPurification`、`TestRetiredBypassAndObservationFacesStayAbsentFromPublicSurface`）

#### Scenario: 公共 Boot 端到端联合回归与异常闭锁

- **WHEN** 经 `assembly.Boot` 驱动主子 Agent 协同回合、混合检索、单轨插件拦截、检查点切卷与重启恢复，并测试已退役后端及失败裁决闭锁
- **THEN** 五大纯化不变量在单次真实运行生命周期内全部成立，异常路径严格闭锁（`TestPurifiedArchitectureInvariantsHoldThroughPublicBoot`、`TestPurifiedBootRefusesRemovedBypassesAndRustVikingBackend`）
