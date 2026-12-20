# Proposal: 04-three-hooks-modules-and-isomorphic-assembly

## Why

M4: meditation/rl/telemetry 三模块真闭环、单次 BuildAll 同构组合根与先排空后全脏 Scope 停机：闭环 features/evolution/meditation 精确 AgentID 命名空间受权构造、活跃 Sessions 注入投递 deliver_to、内建 meditation.md 默认回退与放电前幂等水位；闭环 features/rl 基于 DecisionID 与 ModelObserver 的完整 AttemptRecord 录制、默认 <baseDir>/rl/<agentID> 排他目录锁与持久请求快照落盘；修复 features/telemetry LogObserver 嵌套 message 解码并消除 compress/delivery/meditation 双通道重复折叠；在 assembly 实现单一 baseDir 路径规范化（物理移除 api/document、hostAgent.MaxToolIterations、hostAgent.ReadRoot、Run.promptDir 与 DiagnosticSwitches）、MergePluginMounts 单次 BuildAll（context_window>0 自动激活 compress）、Host.Approvals() 公开句柄、主/子 withSampling 与 declared.Flow 全同构、子 Agent 共享 MCP noCloseToolSet 借用及 Run.Close 先排空子任务后拍全脏 Scope 停机检查点

## What Changes

- `04.401`：重构 features/evolution/meditation 改为构造期注入受宿主 spec.Memory.ReadNamespaces（精确 AgentID 校验，物理移除私设 with.read_namespaces）约束的受权读/提交/注入与活跃 Sessions 端口（使 deliver_to 真实生效，注入反思输入时携带通用无外部投递元标记抑制外部死信，缺省 prompt/prompt_file 回退内建 meditation.md 模板，反思执行前落盘幂等挂号/放电水位防崩溃或停机重跑，仅挂 StatefulConsumer 单通道，清理 reflectionText/snapshot/(*Reflection).Watermark 死函数并将单测中已删 agent.DelegateRequest 迁移至 SubmitDelegated）；重构 features/rl 按 RequestPayload.DecisionID 精确索引请求快照（含工具声明与采样配置，取消/拒单即清理零错位）并经 ModelObserver 落盘完整 AttemptRecord（原生响应/ToolCalls/Usage/Logprobs），默认输出目录按 <baseDir>/rl/<agentID> 隔离加排他目录锁、默认快照持久落盘 <output_dir>/snapshots 并支持跨重启增量校验 seal.json（清理 (*CaptureSink).LossCount 并接入或回卷 (RequestSnapshot).Ref，同步迁移单测至 SubmitDelegated）；修复 features/telemetry.LogObserver 解包嵌套 message 字段并接入 ModelObserver；移除 runtime/compress 的 FactObservers 双挂与 with 双轨窗口参数
- `04.402`：在 assembly 中落地加载期唯一 baseDir=Dir(abs(configPath)) 路径规范化与内建模板决议（物理删除 api/document、assembly/host_document.go 中的 hostAgent.ReadRoot 与 hostAgent.MaxToolIterations、Run.promptDir、withPromptDir、r.hostDoc() 与 assembly/diagnostics.go 未读 DiagnosticSwitches/DiagnosticSwitchesFromEnv，同步更新 cli/cli.go 移除 DiagnosticSwitches 字段与 Run.Diagnostics 第三参数并同步更新同包 assembly/endpoint_gates_test.go），使用 MergePluginMounts（支持 -name 剔除、同名覆盖及 context_window>0 自动挂载 compress）执行每 Agent 单次 BuildAll（移除 assembly/modules.go#combineFlows 私有双流硬拼函数并完整绑定 Agent 级 DeliveryHooks，保留 api/plugin.CombineFlows 供 assembly/wiring.go#withCallHook 消费），暴露 Host.Approvals()/Run.Approvals() 公开句柄，统一主/子 Agent 的 withSampling（Temperature/ThinkingEnabled/ReasoningEffort/MaxTokens）与按 Agent 生效的 MaxCallsPerResponse，修复动态 call_subagent 双系统提示词与父 Flow 遮蔽并在 tool/subagent 借用共享 MCP 时包覆 noCloseToolSet（同步清理 tool/subagent/target.go 零调用死方法 (*Target).SettlementErrors），修正 Run.Close 先校验 CloseRequest、先有界排空常驻循环与异步 subagentCloser（超期汇入 DrainReport.Unsettled）再对 Framework 与全部脏/恢复态变更 Scope 拍取停机检查点

## 边界与依赖

- 依赖：无
- 被依赖方：无
- 接口面：features/evolution/meditation.NewModule；features/rl.Module；features/telemetry.{NewModule,NewLogObserver}；runtime/compress.NewModule；assembly.{Boot,Assemble,Host.Approvals,Run.Approvals,Host.Close}
- 禁止：禁止 meditation 使用 10-bit PartitionID 无命名空间校验水合或私设 with.read_namespaces；禁止 rl 退化为无 DecisionID 的内存 FIFO 或无锁共写同一目录；禁止子 Agent 单轮关闭宿主全局共享 MCP 连接；禁止 Run.Close 在后台子任务排空前提前拍停机快照
