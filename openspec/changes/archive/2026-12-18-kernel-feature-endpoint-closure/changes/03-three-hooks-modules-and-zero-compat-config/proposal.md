# Proposal: 03-three-hooks-modules-and-zero-compat-config

## Why

M3: 三挂点模块真闭环（governance hold 协同、meditation 可重放点火、rl 纯三挂点采集与模块自报诊断）：在 api/plugin 增设轻量可选模块诊断与运行时宿主回调端口；打通 governance action: hold 与 approval 的协同建单（无审批器时 fail-closed）；在 meditation.Module 内闭环驱动 Reflection 循环并将放电/水位推进落为链上可重放事实；使 rl.Module 完全经三挂点自包含采集轨迹并自报诊断

## What Changes

- `03.301`：在 api/plugin 确立模块可选自报诊断读数契约（Bundle.Diagnostics / Flow.Diagnostics）与 ModuleEnv 标准运行时注入端口，修复 governance.Policy 命中 action: hold 时通过 CallPayload 待审元数据委托后序 approval 统一建单（并在 Flow 调用链尾对未被审批器消费建单的待审委托统一执行 fail-closed VerdictDeny 转换），并为 telemetry 模块接入自报诊断读数
- `03.302`：在 features/evolution/meditation.Module.Build 中经 ModuleEnv 完整接线并启动 Reflection 状态机（确保首次 tick 在 RestoreAll 水位恢复与 Loop 就绪后方才求值点火，清理未同步空壳状态字段，将放电与水位推进作为链上可重放事实写入并折叠以防崩溃重复反思，同时自报冥想诊断读数），并将 features/rl.Module 及包内测试改造为纯三挂点（RequestHook + FactObserver + Bundle.Close + 自报诊断）自包含轨迹采集（暂留 CaptureAdapter/CaptureMetaKey 声明供未重装 assembly 过渡编译，由 05.501 级联物理删除）

## 边界与依赖

- 依赖：01-factstore-and-search-purity#01.101、02-checkpoint-fence-and-approval-scope#02.201、02-checkpoint-fence-and-approval-scope#02.202、04-isomorphic-agent-and-subagent-endpoint#04.401、04-isomorphic-agent-and-subagent-endpoint#04.402
- 被依赖方：05-zero-compat-assembly-and-host-closure
- 接口面：api/plugin.Module / api/plugin.Flow / features/evolution/governance.NewModule / features/evolution/meditation.NewModule / features/rl.Module
- 禁止：禁止在 governance 中硬引用 ApprovalManager 具体指针、禁止 meditation 仅内存放电导致崩溃重放重复反思、禁止 rl 模块继续依赖 Loop.SetCapture 内核专口
