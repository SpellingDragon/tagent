# Proposal: 04-isomorphic-agent-and-tools

## Why

M4: 内核回合循环真同构与 7 个工具包 tool/* 擦净重装（保留 tool/spec）：将工具 PreHook[Call] 治理裁决与结果事实落盘内聚进 runtime/agent.Loop.dispatch 内核，消除主/子 Agent 分叉、子输入双重 After pass 与 Backflow 内存回退旁路；擦净重装全部 7 个 tool/*（保留 tool/spec），薄化 tool/subagent 并物理切断其对 features/rl 的反向导入

## What Changes

- `04.401`：统合擦净 runtime/state、runtime/task、runtime/task/approval 与 runtime/agent 四个内核包对齐新统一度量衡契约：将 runtime/state（含实例绑定级技能账本与持久任务/邮箱切片）与 runtime/task/approval（VerdictHold 标准 PreHook[Call] + StatefulConsumer）升级至单层 FactStore 与新 api/plugin，将工具调用的 PreHook[Call] 治理裁决与结果事实落盘内聚进 runtime/agent.Loop.dispatch 内核，消除子 Agent 输入双重 PostHook 缺陷，统一主/子回合尾部动态 RoleSystem，并移除 Loop.Backflow 落盘失败推进内存态的旁路
- `04.402`：按新内核与单层 FactStore 擦净重装全部 7 个 tool/* 包（完整保留 tool/spec，升级 tool/recall 对接 FactStore.ReadSlice 与具名损坏上浮并解除 tool/recall/get_public_test.go 对 assembly 的反向测试导入，薄化 tool/subagent 物理删除对 features/rl 的反向导入、补齐 MCP 解析与动态子 Agent 默认窗口继承、统一 Target/Tool 多轮续调并消除 completeDelegation 吞错）

## 边界与依赖

- 依赖：02-uniform-core-contracts、03-single-layer-factstore-and-search
- 被依赖方：05-core-and-feature-modules-reassembly、06-thin-assembly-and-hosts-closure
- 接口面：runtime/agent.NewLoop / tool/subagent.Builder / tool/spec.NewTool
- 禁止：禁止任何工具（含子 Agent MCP 与 skill_load）绕过 Loop.dispatch 内核 PreHook[Call] 治理、禁止子 Agent 输入事实重复触发两次 PostHook、禁止落盘失败回退推进内存态、禁止 tool/* 导入 features/* 或 assembly
