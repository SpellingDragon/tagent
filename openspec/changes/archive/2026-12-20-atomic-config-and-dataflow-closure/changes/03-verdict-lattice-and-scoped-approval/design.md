# Design: 03-verdict-lattice-and-scoped-approval

从 api/plugin 移除单模块 6 个 ModuleEnv 特权回调、10-bit PartitionID 查询类型与 4 个 MetaHold 前缀 私有常量，将 ComposePre 升级为 {Allow < Hold < Deny} 全序格折叠并新增 rl/telemetry 双模块共享的 ModelObserver 契约；改造 ApprovalManager 接入受围栏提交并移除 BindStore 启动全扫，删除 governance Meta[risk] 后门与双写审计，在 runtime/agent.Loop 单点经会话级 ApprovalBook 结算单工具 VerdictHold 与 fuse 风暴熔断、注入 DecisionID/工具/采样快照触发 ModelObserver、过滤 reflection 外部投递并物理回卷 delegate/fuse 死代码

- `03.301` 触碰集：`api/plugin`
- `03.302` 触碰集：`api/event`, `runtime/task/approval`, `features/evolution/governance`, `runtime/agent`, `runtime/delivery/uniform_delivery_anchor_test.go`
