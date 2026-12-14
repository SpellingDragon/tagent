## ADDED Requirements

### Requirement: 全仓宿主模块 trpc-agent-go 版本锁齐与主子同构回合执行 [C8] [C9]

根模块与全部示例宿主子模块（`examples/cli-host`、`examples/wechat-bot`）的 `go.mod` SHALL 锁定完全一致的 `trpc-agent-go` 版本；`tool/subagent` SHALL 仅通过 `Builder.Bind` 产出 `state.AgentBinding` 并将子 Agent 的首次委派与续跑回合统一交由 `runtime/agent` 内核驱动，生产包 MUST NOT 导入 `trpc-agent-go/runner`。

#### Scenario: 三份 go.mod 版本严格一致

- **WHEN** 解析根模块与两个宿主示例子模块的 `go.mod` 依赖及 `replace` 指令
- **THEN** 三者均指向 `v1.11.2-tagent.3` 且版本漂移检测探针对不一致输入具名判败（`TestAllHostGoModsAlignOnIdenticalTrpcForkVersion`、`TestGoModAlignmentRejectsVersionDriftAcrossHostModules`）

#### Scenario: 子 Agent 回合同构复用尾部动态上下文与单轨插件管线

- **WHEN** 主 Agent 委派子 Agent 执行工具调用与续跑，且宿主挂载了尾部 `EnvironmentInject` 与 `PortCallRuling` 治理插件
- **THEN** 子 Agent 模型请求同样携带尾部常驻 `RoleSystem` 动态上下文与确定性 `ToolOrder`，治理拒绝按单轨管线一致拦截，且生产包对 `trpc-agent-go/runner` 零导入（`TestSubagentTurnExecutesThroughIsomorphicRuntimeAgentKernel`、`TestSubagentZeroTrpcRunnerAndPropagatesPipelineRefusal`）
