# Proposal: 02-uniform-core-contracts

## Why

M2: 擦干净核心接口——四大统一度量衡原语契约定义：在 api/{durable,plugin,config,event} 与 runtime/checkpoint 确立四大统一度量衡正交契约：6 角色单层 FactStore、同构 PreHook/PostHook + 单一 Verdict 串联管线、ADR-0004 参数化 PluginMount/Module 注册表，以及零 fallbackSlices 豁免的 (consumer, scope) 显式空态有状态恢复协议

## What Changes

- `02.201`：在 api/durable 定义 6 角色单层 FactStore 与 FactRecord 契约，在 api/plugin 定义单一 Verdict 枚举、同构可串联 PreHook/PostHook（RequestHook/CallHook/DeliveryHook/FactObserver）及参数化 Module/Bundle 注册表契约，在 api/config 落地兼容裸名与 with 参数对象的 PluginMount 声明并清理 api/event 冗余机制载荷
- `02.202`：在 runtime/checkpoint 建立统一的 StatefulConsumer 协议与按 (consumer, scope) 二维追踪的通用检查点快照/恢复协调器，物理移除 fallbackSlices 7 个内置豁免名单、全局一维 restoredSlices 误判以及对 runtime/{agent,state,task,task/approval} 具体消费者切片的反向导入耦合，实现零待办显式空状态整块替换与单水位增量回放

## 边界与依赖

- 依赖：01-debt-purge-and-hotreload-removal
- 被依赖方：03-single-layer-factstore-and-search、04-isomorphic-agent-and-tools、05-core-and-feature-modules-reassembly
- 接口面：api/durable.FactStore / api/plugin.Module / api/plugin.Pipeline / api/config.PluginMount / runtime/checkpoint.StatefulConsumer
- 禁止：禁止在 api/plugin 保留多套冲突裁决枚举、禁止在 runtime/checkpoint 保留 fallbackSlices 内置特权豁免或全局一维 restoredSlices、禁止用省略切片代替零待办显式空态
