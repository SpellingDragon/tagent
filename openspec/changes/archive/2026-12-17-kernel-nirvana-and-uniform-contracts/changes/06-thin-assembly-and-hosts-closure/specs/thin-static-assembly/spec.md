## ADDED Requirements

### Requirement: 极薄静态组合根零镜像、零全局表、零内存旁路与实质瘦身 [C12]

`assembly` SHALL 仅承担一次性静态配置解码、`FactStore` 打开与 `Module` 注册表拼装接线，非测试生产代码规模 MUST 压降至 `<= 4500` 行；`syncDeliveryMirror` 双写镜像、41 方法匿名接口别名、匿名嵌入结构体塞装、进程全局 `skillLoads` 表及 `fileFixer` 事实写入失败回退内存态的旁路 MUST 物理移除。

#### Scenario: 双同名 AgentID Host 隔离、文件事实失败闭锁且组合根实质瘦身

- **WHEN** 同进程启动两个含同名 AgentID 的 `Host` 并发加载不同技能、注入文件事实写入失败，并统计 `assembly` 非测试行数与结构
- **THEN** 双 `Host` 技能正文互不污染、文件事实写失败立即 `FailClosed` 拒绝请求，且 `assembly` 零镜像零匿名塞装行数达标（`TestThinStaticAssemblyEliminatesMirrorsGlobalSkillMapAndFileFactBypass`、`TestThinStaticAssemblyRefusesFileFactCommitFailureFailClosed`）

### Requirement: CLI、双独立宿主示例模块与精简架构守卫全量对齐 [C13]

`cli`、`examples/cli-host`、`examples/wechat-bot`、`tests/integration/...` 与 `golden/runtime` 架构及持久真相守卫 SHALL 全部对齐至静态四大统一度量衡内核，三份 `go.mod` 独立构建与 `scripts/lint.sh` MUST 零错误通过且零残留已退役机制条目。

#### Scenario: 三模块构建与精简架构守卫全绿

- **WHEN** 运行 `cli`、两套 `examples` 构建测试及精简架构与持久真相守卫正负校验
- **THEN** 全部宿主模块编译运行通过，且架构守卫准确拦截越界导入与已废弃配置字段（`TestCLIAndExampleHostsBuildAndRunCleanlyOnStaticUniformKernel`、`TestArchitectureGuardsRejectBypassAndRemovedLegacyConfig`）

### Requirement: 公共 Boot 入口极简底盘同构与全模块可插拔选装涅槃闭环 [C14]

通过公共 `assembly.Boot` 入口，系统 SHALL 既能在零可选特性下以最小四大度量衡内核独立完成主/子全工具面受治回合与单层 `FactStore` 持久恢复，又能在按注册表逐件选装全部工作模块（含 `tool/spec`、`delivery`、`compress`、`approval`、`governance`、`telemetry`、`meditation`、`rl`）时零私有后门协同闭合，且全仓保持零非 ADR 文档负债。

#### Scenario: 最小底盘与全量选装双模态端到端闭合

- **WHEN** 经 `assembly.Boot` 先后运行最小底盘与全量选装宿主，历经主/子 `MCP`+`skill_load` 受治调用、分段召回、混合检索、出站结算切卷及崩溃重开
- **THEN** 最小底盘与全量选装均零漏回放、零旧义务复活、零治理逃逸、零历史全扫白读且零非 ADR 文档负债（`TestNirvanaMinimalKernelUniformContractsAndIsomorphism`、`TestNirvanaModularReassemblyZeroBypassesAndZeroDocDebt`）
