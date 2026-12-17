# Design: 02-uniform-core-contracts

02.201 先冻结 api 层原语卡尺（FactStore、同构 PreHook/PostHook + Verdict、参数化 PluginMount/Module）并清理 api/event 旧测试反向导入，使 api/... 零上层依赖以解锁域 03 单层存储实现；02.202 在 03.302 完成后在 runtime/checkpoint 落地通用 (consumer, scope) 二维独立水位与显式空态 StatefulConsumer 协调器，并物理剥离 runtime/checkpoint 对 runtime/{agent,state,task,task/approval} 的硬编码切片依赖。

- `02.201` 触碰集：`api/config`, `api/document`, `api/durable`, `api/event`, `api/plugin`, `api/plugin/material.go`, `api/plugin/uniform_contracts_anchor_test.go`, `api/view`
- `02.202` 触碰集：`runtime/checkpoint`, `runtime/checkpoint/quiet.go`, `runtime/checkpoint/uniform_consumer_anchor_test.go`
