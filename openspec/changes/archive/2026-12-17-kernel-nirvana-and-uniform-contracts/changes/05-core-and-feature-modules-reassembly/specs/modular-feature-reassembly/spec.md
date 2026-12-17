## ADDED Requirements

### Requirement: 核心消费者（交付、压缩、审批、查询）平权选装与零复活恢复 [C9]

`runtime/delivery`、`runtime/compress` 与 `runtime/task/approval` SHALL 作为标准 `Module` / `StatefulConsumer` / `PreHook` 平权运行，零依赖宿主反向回调袋或双写镜像；会话待办归零拍下检查点后重启 MUST 凭显式空状态整块清空旧未结项，已确认 `sent` 的交付与已答压缩请求 MUST NOT 复活重发；交付裁决管线报错时 MUST 严格 `FailClosed` 阻断。

#### Scenario: 已结交付与压缩重启零复活且交付裁决错误严格闭锁

- **WHEN** 旧检查点含未结交付与压缩请求，结算清空并拍新会话检查点后重启，或注入交付管线错误
- **THEN** 旧欠账被显式空态清空零重发零全库补扫，管线错误立即闭锁阻断外发（`TestDeliveryCompressAndApprovalReassembleAsUniformConsumersWithoutResurrection`、`TestDeliveryFailsClosedOnPipelineErrorWithoutHostCallbackBag`）

### Requirement: 治理、遥测与冥想参数化 Module 选装及 anchors.json 旁路清零 [C10]

`features/telemetry`、`features/evolution/governance` 与 `features/evolution/meditation` SHALL 全部经参数化 `Module.Build` 自解码配置并产出标准 `PreHook`/`PostHook`/`StatefulConsumer`；冥想状态机的水位与电荷 MUST 经统一 `StatefulConsumer` 与单层 `FactStore` 持久恢复，MUST NOT 在文件系统读写旁路 `anchors.json`。

#### Scenario: 三特性模块参数化挂载且冥想重启零旁路文件

- **WHEN** 通过 `Module.Build` 挂载三特性驱动充电放电并重启恢复，或传入非法模块参数
- **THEN** 冥想水位跨重启精确恢复且工作目录零 `anchors.json`，非法参数被具名拒绝（`TestGovernanceTelemetryAndMeditationMountViaModuleWithoutAnchorsFile`、`TestFeatureModulesRefuseInvalidParamsAndCorruptState`）

### Requirement: RL 轨迹同构观察 Module 重装与评测台架对齐 [C11]

`features/rl`（含 `features/rl/sample`）SHALL 通过标准观察 `Module` 接入主/子同构回合，统一记录真实链上 `DecisionID`、`PromptVersion` 与 `ToolOrder`，写盘错误 MUST 计入损失并具名上浮（严禁 `_, _` 静默吞错），且 `bench/*` 全子包同步对齐。

#### Scenario: 主子回合轨迹身份同构且采集写错不静默吞没

- **WHEN** 启用 RL 采集 `Module` 执行主 Agent 与子 Agent 委派回合、运行 `sample`/`bench` 校验并注入写失败
- **THEN** 主子轨迹均绑定真实链上决策身份与工具顺序，写失败准确递增损失并报错（`TestRLModuleCapturesIsomorphicMainAndSubagentDecisionsWithoutSwallowingErrors`、`TestRLModuleReportsRecordingLossOnWriteFailure`）
