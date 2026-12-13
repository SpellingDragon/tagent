# Proposal: 05-assembly-subsystem-extraction

## Why

M5: 组合根 assembly 三大子系统下沉与架构棘轮守恒：将压缩折叠、交付义务账本与检查点恢复三大领域引擎从 assembly/ 下沉至 memory/replay、runtime/compress、runtime/delivery 与 runtime/checkpoint，保持概念预算棘轮零抬升

## What Changes

- `05.501`：将年龄折叠、摘要提炼与压缩消费及压缩检查点切片从 assembly/ 下沉至 memory/replay 与 runtime/compress 并同步架构真源
- `05.502`：将交付义务账本、重试投递、挂起审批与交付检查点切片从 assembly/host_delivery*.go 下沉至 runtime/delivery 并同步架构真源
- `05.503`：将检查点切点协调、未答尾链判定与输入任务治理切片编排下沉至 runtime/checkpoint，确保 assembly 净减 >=5500 行且概念棘轮不抬升

## 边界与依赖

- 依赖：01-scoped-storage-and-lazy-boot、03-tail-dynamic-context
- 被依赖方：06-coherence-and-contract-sync
- 接口面：assembly.NewAgeFoldPlugin / assembly.HeldDeliveries / assembly.Assemble
- 禁止：禁止下沉子包反向依赖 assembly、禁止抬升概念预算棘轮上限（new <= 59, exported_interfaces <= 85）、禁止新建产品文件超过 500 行
