## ADDED Requirements

### Requirement: Loop.dispatch 内核级全工具面治理落盘与单次事后观测同构 [C7]

`runtime/agent.Loop.dispatch` SHALL 在内核层对一切工具调用（无论来自主 Agent 或子 Agent，无论属常规工具、`MCP` 工具或 `skill_load`）强制执行统一 `PreHook[Call]` 链与结果事实持久化；每条已提交输入与产出事实 MUST 恰执行一次 `PostHook` 观测趟；主/子回合 SHALL 同构组装尾部动态 `RoleSystem`（含实时 `PromptSource` 与实例绑定级已加载技能正文）；事实落盘失败时 MUST 立即中断当轮推进，严禁回退内存态继续执行。

#### Scenario: 主子全工具面内核受治且单次观测零内存旁路

- **WHEN** 主/子回合调用常规、`MCP` 与 `skill_load` 工具并触发 `PreHook` 拦截或注入 `Backflow` 落盘错误
- **THEN** 所有工具均受 `FailClosed` 治理拦截、子输入仅触发 1 次 `PostHook`、落盘失败立即阻断内存回流（`TestLoopDispatchEnforcesKernelGovernanceSinglePostHookAndTailSystem`、`TestLoopRefusesUnwrappedBypassAndBackflowCommitFailure`）

### Requirement: 7 个 tool/* 纯净重装、保留 tool/spec 与切断 subagent->rl 反向边 [C8]

`tool/{exec,file,knowledge,mcp,recall,spec,subagent}` SHALL 零导入 `features/*` 或 `assembly`；`tool/spec` MUST 作为 Agent 可用工具完整保留；`tool/subagent` 的 `Tool` 与 `Target` 两入口 SHALL 一致支持多轮续调、`MCP` 工具集解析与默认窗口预算继承，且任务结算失败 MUST 具名上浮。

#### Scenario: 工具层零反向依赖、spec 保留且子 Agent MCP/结算闭锁

- **WHEN** 扫描 `tool/*` 导入图并驱动 `tool/spec`、`tool/recall` 及带 `MCP`/续轮的 `tool/subagent`（含注入 `MCP`/结算错误）
- **THEN** `tool/* -> features/*` 边为 0、`tool/spec` 正常工作、子 Agent `MCP` 受治理且错误具名上浮（`TestAllToolAdaptersCleanWithSubagentZeroRLImportAndSpecRetained`、`TestSubagentPropagatesMCPAndSettlementErrorsFailClosed`）
