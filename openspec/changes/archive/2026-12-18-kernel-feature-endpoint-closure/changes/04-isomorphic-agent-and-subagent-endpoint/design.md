# Design: 04-isomorphic-agent-and-subagent-endpoint

修复 runtime/agent.Loop 在动态/声明式子 Agent 上的 Flow 治理继承、全事实单次规范事件体 FactObserver 观测、尾部动态 RoleSystem 组装、Loop.observed 有界窗口与有界停机排空；物理剪除 tool/subagent 中未接线的多轮 continuation 续接表与独立 capture 封口孤岛，并修复 assembly 工具装配对声明式子 Agent exec/mcp_* 工具的静默剥离与提示词吞错

- `04.401` 触碰集：`runtime/agent`, `runtime/compress`
- `04.402` 触碰集：`tool/subagent`, `assembly/tools.go`, `assembly/subagent_tools_endpoint_test.go`
