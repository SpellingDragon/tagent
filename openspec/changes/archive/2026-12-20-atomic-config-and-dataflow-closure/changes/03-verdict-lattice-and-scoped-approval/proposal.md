# Proposal: 03-verdict-lattice-and-scoped-approval

## Why

M3: 纯粹三挂点契约、{Allow < Hold < Deny} 全序格与执行核会话级单一审批账本：从 api/plugin 移除单模块 6 个 ModuleEnv 特权回调、10-bit PartitionID 查询类型与 4 个 MetaHold 前缀 私有常量，将 ComposePre 升级为 {Allow < Hold < Deny} 全序格折叠并新增 rl/telemetry 双模块共享的 ModelObserver 契约；改造 ApprovalManager 接入受围栏提交并移除 BindStore 启动全扫，删除 governance Meta[risk] 后门与双写审计，在 runtime/agent.Loop 单点经会话级 ApprovalBook 结算单工具 VerdictHold 与 fuse 风暴熔断、注入 DecisionID/工具/采样快照触发 ModelObserver、过滤 reflection 外部投递并物理回卷 delegate/fuse 死代码

## What Changes

- `03.301`：纯化 api/plugin：物理删除 FactQuery/FactReference/InjectReceipt、ModuleEnv 中 Lifecycle/Ready/QueryFacts/ReadFact/CommitFact/InjectInput/Meta 7 个单使用方字段以及 MetaHoldRequested/MetaHoldReason/MetaHoldRule/MetaHoldRisk 4 个私有常量与 composeGuardedCall（并将 api/plugin/three_hooks_diagnostics_anchor_test.go 重构为纯 api/plugin 自包含测试，移除对 governance/telemetry/approval 的反向测试导入）；将 ComposePre 确立为 {Allow < Hold < Deny} 三值全序格折叠（Deny 短路否决，Hold 保留首个待审裁决并继续执行后序钩子，无 Deny 则返回 VerdictHold）；在 RequestPayload 补齐只读 DecisionID/ToolDeclarations/Sampling 快照，并新增 rl 与 telemetry 共用的 ModelObservation 与 ModelObserver = PostHook[ModelObservation]（集成于 Bundle 与 Flow）
- `03.302`：改造 runtime/task/approval.ApprovalManager 接入统一受围栏提交回调、物理删除启动全盘扫描 BindStore（同步迁移 runtime/delivery/uniform_delivery_anchor_test.go 的 BindStore 调用，保留 NewApprovalManager(dir,ttl,opts...) 与 Request 在役契约）并提供按 durable.Session(addr) 结算的 ResolveHold/LookupIn（approval 模块可选 with.tools 仅返回标准 plugin.Hold）；在 features/evolution/governance 删除 in.Meta[risk] 降级后门、双写审计缓冲与冗余 FactObservers 双挂（命中 hold 直接返回 plugin.Hold）；在 runtime/agent.Loop 单点经实例绑定的 ApprovalBook 结算 VerdictHold（Approved 解封执行、Denied 拒绝、Pending 建单写唯一一条完整审计记录、未绑账本 fail-closed 转 Deny），将 fuse.go 改为 RequestIn/LookupIn(inv.Address) 隔离会话，在 decideWith 注入 DecisionID/工具/采样快照并触发 Flow.ModelObserve，令 FactObservation 携带真实 Seq/PayloadSHA256 且仅对新落盘帧单次触发，通过 api/event 通用非特性命名无外部投递元标记抑制后台静默会话产生外部 delivery_owed（遵守 check_feature_boundary R3 严禁在 runtime/ 生产源码出现 reflection 或 meditation 字面量/标识符），修复 Consumers.mount 并发锁，物理删除零生产调用的 delegate_port.go（DelegateRequest/DelegateResult/(*Loop).Delegate）、delegate.go 多轮死方法（RestoreEntry/ReopenRound/CanReopenRound/AbandonRound）、consumer.go 死方法 (*Consumers).Resting、loop.go 死方法 drivesAddress 及失实注释、fuse.go 未使用全局单例（保留 Delegation/Delegator/DelegationTasks/CloseRequest/DrainReport 在役契约）

## 边界与依赖

- 依赖：无
- 被依赖方：无
- 接口面：api/plugin.{ComposePre,NewFlow,Verdict,RequestPayload,ModelObservation,ModelObserver,ModuleEnv,Bundle}；runtime/task/approval.{ApprovalManager,ResolveHold,RequestIn,LookupIn,Decide}；features/evolution/governance.NewModule；runtime/agent.{Loop,SetApprovalBook}
- 禁止：禁止在 api/plugin 保留单模块专属回调、PartitionID 或 MetaHold 前缀 常量；禁止 governance 读取 Meta[risk] 覆盖规则等级或双写审计；禁止 fuse.go 使用零地址 Framework() 跨会话共享熔断单
