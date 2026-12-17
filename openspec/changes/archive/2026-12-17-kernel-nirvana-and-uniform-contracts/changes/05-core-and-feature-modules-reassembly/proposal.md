# Proposal: 05-core-and-feature-modules-reassembly

## Why

M5: 核心消费者与可选特性按四大度量衡逐件平权选装：将原特权核心消费者（delivery、compress、approval、query）与全部保留的 features/*（telemetry、governance、meditation、rl/sample 及 bench/*）改造为仅依赖公开四大标准契约（Module/PreHook/PostHook/StatefulConsumer/FactStore）的平权选装件，彻底消除空切片复活、宿主回调袋与 anchors.json 旁路文件

## What Changes

- `05.501`：按统一 StatefulConsumer、PreHook/PostHook、Module 与单层 FactStore 重装 runtime/delivery（拔除 29 方法回调袋、写入显式空态阻断旧 sent 复活、管线错误严格 FailClosed）、runtime/compress（退出 fallbackSlices、删除全库补扫、写入显式空态）及 runtime/query 只读诊断投影，并联合已在 04.401 擦净的 approval 验证核心消费者平权零复活恢复
- `05.502`：将 features/telemetry、features/evolution/governance 与 features/evolution/meditation 改造为自解码参数的统一 Module（产出标准 PreHook/PostHook/StatefulConsumer），并将 meditation 能量与水位持久化完全收归统一 StatefulConsumer 与单层 FactStore，物理移除无 fsync 的旁路 anchors.json AnchorStore
- `05.503`：将已拔除 0007 模型租约的 features/rl（含 features/rl/sample）重装为标准观察 Module，统一接入 runtime/agent 主/子同构回合以采集真实链上 DecisionID、PromptVersion 与 ToolOrder（严禁静默吞错），并同步对齐 bench/* 五个评测台架包（锚点测试不触发 examples/wechat-bot BuildBridge 子进程编译，示例宿主构建统一归 06.602）

## 边界与依赖

- 依赖：02-uniform-core-contracts、03-single-layer-factstore-and-search、04-isomorphic-agent-and-tools#04.401
- 被依赖方：06-thin-assembly-and-hosts-closure
- 接口面：runtime/delivery.NewHost / runtime/compress.NewConsumer / features/evolution/meditation.Module / features/evolution/governance.Module / features/telemetry.Module / features/rl.Module
- 禁止：禁止保留 29 方法宿主回调袋或双写镜像、禁止零欠账省略切片导致旧 sent/compress 复活、禁止交付管线报错吞错 Fail-Open、禁止保留无 fsync 的 anchors.json 旁路文件、禁止 RL 采集静默吞错
