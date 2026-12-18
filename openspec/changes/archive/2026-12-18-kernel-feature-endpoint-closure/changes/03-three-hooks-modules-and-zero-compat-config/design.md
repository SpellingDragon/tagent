# Design: 03-three-hooks-modules-and-zero-compat-config

在 api/plugin 增设轻量可选模块诊断与运行时宿主回调端口；打通 governance action: hold 与 approval 的协同建单（无审批器时 fail-closed）；在 meditation.Module 内闭环驱动 Reflection 循环并将放电/水位推进落为链上可重放事实；使 rl.Module 完全经三挂点自包含采集轨迹并自报诊断

- `03.301` 触碰集：`api/plugin`, `features/evolution/governance`, `features/telemetry`
- `03.302` 触碰集：`features/evolution/meditation`, `features/rl`
