# Proposal: 04-subagent-kernel-isomorphism

## Why

M4: 主子 Agent 执行内核同构与全仓 go.mod 对齐：对齐 examples/cli-host 与 examples/wechat-bot 的 go.mod 至 v1.11.2-tagent.3，并拔除 tool/subagent 的 trpc runner 双轨使子 Agent 首次委派与续跑全量经 runtime/agent 同构内核执行

## What Changes

- `04.401`：将 examples/cli-host/go.mod 与 examples/wechat-bot/go.mod（含 go.sum）中的 trpc-agent-go 版本及 replace 指令统一升级至主仓锁定的 v1.11.2-tagent.3 并通过依赖债务校验
- `04.402`：从 tool/subagent/builder.go 零兼容移除 trpc-agent-go/runner、llmagent、session 导入及 Sessions/Build/Serve 双轨入口，同步改造 continuation.go、tool.go、handoff.go、capture.go、assembly/{run.go,host_tools.go,tools.go} 与子回合测试调用方，使子 Agent 首次委派与续跑统一走 runtime/agent 同构回合内核

## 边界与依赖

- 依赖：01-unidirectional-layers-and-state-ownership#01.101、02-single-track-material-pipeline#02.202
- 被依赖方：06-coherence-and-ratchet-closure
- 接口面：tool/subagent.Builder.Bind / tool/subagent.New / runtime/agent.Consumer
- 禁止：禁止在生产包保留 trpc-agent-go/runner 导入、禁止保留 Builder.Build/Serve 兼容开关、禁止子模块 go.mod 与根模块 trpc-agent-go 版本不一致
