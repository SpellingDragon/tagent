# Proposal: 05-zero-compat-assembly-and-host-closure

## Why

M5: 零兼容配置去糖、零特判静态组合根、有界真排空 Close 与双宿主/守卫封顶：清零 api/config 与 assembly 旧特性专属配置节兼容糖、Loop.SetCapture 内核录制专口、组合根具体插件指针强转及 DiagnosticReport 特性专属槽位；收口 Run.Close 真排空、同步任务通知回流、SetDeliveryPending 接线与全活跃作用域检查点；将 golden/runtime 守卫表例外全部清零并迁移 examples/wechat-bot 双 YAML 与架构文档至终态

## What Changes

- `05.501`：物理移除 api/config.MeditationSpec/TelemetrySpec 及 assembly/host_document.go 全部旧特性专属配置节兼容糖，移除 runtime/agent.Capture 接口与 Loop.SetCapture 专口（同步清理 examples/contract/runtime_agent/Capture_example.go 契约样例与 golden/runtime/durable_truth.json 的 assembly.trajectory-capture 条目）、assembly 对 rl 的预扫描（级联物理删除 features/rl 中零引用的 CaptureAdapter/CaptureMetaKey 过渡桥）与 *delivery.Consumer 具象强转，将 DiagnosticReport 特性字段泛化为通用 Modules 读数映射并在 combineFlows 中合并 Diagnostics 与链尾待审守卫（同步 cli 与关联集成测试断言，严禁修改签字锁定的 endpoint_closure_symptom_test.go），确保 RestoreAll 与 Loop 就绪后激活模块运行钩子，并收口 Run.Close 有界真排空、提交围栏接线、SetDeliveryPending 接线、deliverTaskNotice 回流确认、Run.events 有界缓存及 Framework/全受触碰会话停机检查点
- `05.502`：收紧 golden/runtime/architecture.json（将 tool/subagent→features/rl 与 features/evolution/governance→runtime/task/approval 由 allow 移入 forbidden 并清理残留 Builder.Capture 描述），清零 golden/runtime/schema_allowlist.json 的 meditation 例外并复核 durable_truth.json 零陈旧条目，修复 golden/runtime/scenarios.json 全部 4 条悬空测试锚并补强验收加载器的锚点符号存在性校验，同步收紧 scripts/gates/*，将 examples/wechat-bot/tagent.yaml、tagent.rl.yaml 及包内测试内联旧 storage 配置节迁移至纯 plugins 标准挂载，更新 docs/adr/0009-feature-endpoint-and-pure-three-hooks.md、docs/ARCHITECTURE.md 与 docs/LINT_AND_CI.md，打通全部 4 条首日直译症状总锚由红转绿

## 边界与依赖

- 依赖：01-factstore-and-search-purity#01.102、02-checkpoint-fence-and-approval-scope#02.201、02-checkpoint-fence-and-approval-scope#02.202、03-three-hooks-modules-and-zero-compat-config#03.301、03-three-hooks-modules-and-zero-compat-config#03.302、04-isomorphic-agent-and-subagent-endpoint#04.401、04-isomorphic-agent-and-subagent-endpoint#04.402
- 被依赖方：无
- 接口面：api/config.DecodeStrict / assembly.Boot / assembly.Assemble / (*assembly.Run).Diagnostics / (*assembly.Run).Close / cli.Main
- 禁止：禁止在 api/config 或 host_document.go 保留任何特性专属配置节语法糖、禁止在 assembly 保留任何具体插件类型断言或特定特性诊断结构体、禁止 Run.Close 在 StopResidentsWithin 后调用强制无界 Stop()
