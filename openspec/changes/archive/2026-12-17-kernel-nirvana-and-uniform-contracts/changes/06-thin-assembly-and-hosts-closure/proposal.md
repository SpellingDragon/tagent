# Proposal: 06-thin-assembly-and-hosts-closure

## Why

M6: 极薄静态组合根 assembly 重装、全宿主示例对齐与全域涅槃联合闭环：将 20,323 行的巨型 assembly 坍缩重装为仅执行静态配置解析、单层 FactStore 打开与统一 Module 注册表拼装的极薄组合根（物理移除 41 方法匿名接口、双写镜像、进程全局 skillLoads、fileFixer 内存回退与匿名嵌套塞装），对齐 cli、examples/{cli-host,wechat-bot}、集成测试与精简架构守卫，并在公共 Boot 入口完成涅槃重生全域闭环

## What Changes

- `06.601`：将 assembly 重装为极薄静态组合根：统一通过 Module 注册表拼装核心消费者与可选特性，物理删除 41 方法匿名接口、29 方法宿主回调袋、syncDeliveryMirror 双写镜像、4 个匿名嵌入塞装结构体、进程全局 var skillLoads 以及 fileFixer 写链失败内存回退旁路，将 assembly 非测试生产代码压降至 <=4500 LOC
- `06.602`：对齐 cli、examples/cli-host 与 examples/wechat-bot 双独立宿主模块、tests/integration/** 集成测试集以及精简后的 golden/runtime/{architecture,durable_truth,plugin_mounts,assembly_symbols}.json 架构与三挂点守卫（清除 rustviking/Observer/0007 过时登记），确保三模块构建与 scripts/lint.sh 全绿
- `06.603`：在公共 assembly.Boot 入口完成涅槃重生全域端到端联合验收（最小零特性内核与全量选装工作集双模态运行、主子全工具面 FailClosed 治理、6 角色单层 FactStore 零放大、统一 (consumer, scope) 零复活恢复与零非 ADR 文档负债）并完成全套契约收敛验证

## 边界与依赖

- 依赖：04-isomorphic-agent-and-tools、05-core-and-feature-modules-reassembly
- 被依赖方：无
- 接口面：assembly.Boot / assembly.Assemble / cli.NewCLI / cli.Main
- 禁止：禁止在 assembly 保留 syncDeliveryMirror 双写镜像、禁止保留 41 方法未导出匿名接口别名或匿名嵌入结构体字段伪装、禁止保留进程全局 var skillLoads 或文件事实落盘失败内存回退、禁止保留任何未接线的死特判符号
