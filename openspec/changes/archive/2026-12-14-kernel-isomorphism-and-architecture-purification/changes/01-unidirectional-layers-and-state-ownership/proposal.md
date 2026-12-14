# Proposal: 01-unidirectional-layers-and-state-ownership

## Why

M1: 单向分层闭锁与组合根领域状态所有权下沉：切断 runtime/checkpoint->features 与 memory/query->runtime 两条反向依赖并将压缩、交付、检查点、代际重载与 RL 租约运行现场从 assembly.Run 归位至各自领域宿主，压降 assembly.Run 至 <=35 字段

## What Changes

- `01.101`：切断 runtime/checkpoint/slices.go 对 features/evolution/governance 的反向导入（改为匿名结构契约），并将只读运行诊断投影包由 memory/query 整体迁入 runtime/query（同步 examples/contract/runtime_query、assembly/cli/集成测试导入与架构门禁配置）
- `01.102`：将压缩折叠、交付义务账本与检查点惰性恢复的运行现场字段及互斥锁从 assembly.Run 下沉至 runtime/compress、runtime/delivery 与 runtime/checkpoint 领域宿主内部（零新增未绑定导出类型），以领域方法取代散装闭包回调群
- `01.103`：将代际热重载发布面（GenerationFaces/GenerationConsumer 迁入 runtime/state）与 RL 租约采样状态（下沉 features/rl）移出 assembly.Run，将 assembly.Run 字段总数从 95 压降至 <=35 个顶层装配与关闭门控句柄

## 边界与依赖

- 依赖：无
- 被依赖方：02-single-track-material-pipeline、03-sublinear-query-and-bounded-search、04-subagent-kernel-isomorphism、05-honest-durable-storage、06-coherence-and-ratchet-closure
- 接口面：runtime/checkpoint.SeatGovernanceSlice / runtime/query.NewProjection / assembly.Assemble
- 禁止：禁止 memory/* 导入 runtime/*、禁止 runtime/* 导入 features/*、禁止向压缩/交付/检查点子系统继续传散装闭包回调群、禁止突破 new_max<=59
