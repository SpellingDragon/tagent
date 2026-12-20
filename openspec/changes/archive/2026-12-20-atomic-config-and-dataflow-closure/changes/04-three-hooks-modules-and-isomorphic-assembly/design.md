# Design: 04-three-hooks-modules-and-isomorphic-assembly

闭环 features/evolution/meditation 精确 AgentID 命名空间受权构造、活跃 Sessions 注入投递 deliver_to、内建 meditation.md 默认回退与放电前幂等水位；闭环 features/rl 基于 DecisionID 与 ModelObserver 的完整 AttemptRecord 录制、默认 <baseDir>/rl/<agentID> 排他目录锁与持久请求快照落盘；修复 features/telemetry LogObserver 嵌套 message 解码并消除 compress/delivery/meditation 双通道重复折叠；在 assembly 实现单一 baseDir 路径规范化（物理移除 api/document、hostAgent.MaxToolIterations、hostAgent.ReadRoot、Run.promptDir 与 DiagnosticSwitches）、MergePluginMounts 单次 BuildAll（context_window>0 自动激活 compress）、Host.Approvals() 公开句柄、主/子 withSampling 与 declared.Flow 全同构、子 Agent 共享 MCP noCloseToolSet 借用及 Run.Close 先排空子任务后拍全脏 Scope 停机检查点

- `04.401` 触碰集：`features/evolution/meditation`, `features/rl`, `features/telemetry`, `runtime/compress`, `runtime/delivery`
- `04.402` 触碰集：`api/config`, `api/document`, `assembly`, `cli`, `tool/subagent`
