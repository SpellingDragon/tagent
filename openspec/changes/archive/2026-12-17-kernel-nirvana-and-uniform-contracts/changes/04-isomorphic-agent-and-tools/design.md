# Design: 04-isomorphic-agent-and-tools

04.401 一次性统合 runtime/state、runtime/task、runtime/task/approval 与 runtime/agent 四个完整内核包（消除跨包写面断档，内聚实例绑定级技能账本、持久任务账、审批 PreHook[Call] 与 Loop.dispatch 内核治理落盘及尾部动态 RoleSystem）；04.402 随后在 tool/* 层拔除 tool/subagent 对 features/rl 的反向依赖、解除 tool/recall/get_public_test.go 对 assembly 的反向测试导入、补齐 MCP 解析与 Target/Tool 统一续轮，并保持 tool/spec 完整可用。

- `04.401` 触碰集：`runtime/agent`, `runtime/agent/isomorphic_dispatch_anchor_test.go`, `runtime/agent/loop.go`, `runtime/state`, `runtime/task`, `runtime/task/approval`
- `04.402` 触碰集：`tool/exec`, `tool/file`, `tool/knowledge`, `tool/mcp`, `tool/recall`, `tool/spec`, `tool/subagent`, `tool/subagent/builder.go`, `tool/subagent/subagent_clean_anchor_test.go`
