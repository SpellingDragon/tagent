# Proposal: 04-isomorphic-agent-and-subagent-endpoint

## Why

M4: 主/子 Agent 100% 同构执行核与未接线 subagent 多轮续接孤岛物理剪除：修复 runtime/agent.Loop 在动态/声明式子 Agent 上的 Flow 治理继承、全事实单次规范事件体 FactObserver 观测、尾部动态 RoleSystem 组装、Loop.observed 有界窗口与有界停机排空；物理剪除 tool/subagent 中未接线的多轮 continuation 续接表与独立 capture 封口孤岛，并修复 assembly 工具装配对声明式子 Agent exec/mcp_* 工具的静默剥离与提示词吞错

## What Changes

- `04.401`：在 runtime/agent.Loop 与 Delegator 中打通实例级绑定 Flow 的治理继承与 observeOnce 动态/声明式子 Agent 全事实单次观测，将 factObservationOf 载荷统一为与 runtime/compress DecodeEventBody 兼容的规范事件体并为 Loop.observed 设界，支持子 Agent 共享尾部动态 RoleSystem 提示词组装，且完善 StopResidentsWithin(deadline) 有界排空与超时收束
- `04.402`：物理删除 tool/subagent/continuation.go、continuation_test.go、capture.go 与 capture_test.go（收敛 subagent.NewTool 为无死返回值的纯粹单轮委派，消除 Builder.Bind 空 Flow 遮蔽并将委派执行纳入受控生命周期），同时修复 assembly/tools.go 完整保留声明式子 Agent 的 exec/mcp_call/mcp_discover 工具面、绑定同构 PromptSource 并拒绝静默吞掉缺失提示词文件错误

## 边界与依赖

- 依赖：01-factstore-and-search-purity#01.101、01-factstore-and-search-purity#01.102、02-checkpoint-fence-and-approval-scope#02.201、02-checkpoint-fence-and-approval-scope#02.202
- 被依赖方：03-three-hooks-modules-and-zero-compat-config、05-zero-compat-assembly-and-host-closure
- 接口面：runtime/agent.NewLoop / runtime/agent.NewDelegator / tool/subagent.NewTool / tool/subagent.NewTarget
- 禁止：禁止保留未接线的 continuationTable 或 subagent 独立轨迹封口包装器、禁止在 assemblyOf 中剥离目标子 Agent 显式声明的 exec 或 mcp_* 工具、禁止动态子 Agent 因空 Flow 跳过治理或跳过 FactObserver
