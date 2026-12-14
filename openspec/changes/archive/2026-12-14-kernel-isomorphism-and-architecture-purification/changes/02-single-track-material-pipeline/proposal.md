# Proposal: 02-single-track-material-pipeline

## Why

M2: 插件管线彻底单轨化至 Instance.Material()：在 api/plugin.Pipeline 内激活 p.governors 消费并纳入 PortDeliveryRuling，令治理、交付裁决与遥测观测全量走 Instance.Material() 单轨管线，物理删除 WithPolicy/WithDeliveryRuler/WithObserver 及 ObservationSource/ObservationSink/Observer 旁路

## What Changes

- `02.201`：在 api/plugin 内新增 PortDeliveryRuling（TimingPreSideEffect / FailureFailClosed）与 Pipeline.JudgeCall/JudgeDelivery 以实际消费 p.governors 和交付裁决器，令 governance.Policy 实现 plugin.Instance，并物理删除零消费 ObservationSource 及其契约范例与外部编译期接口断言
- `02.202`：全仓拔除 assembly.WithPolicy、declaredGovernorOf、WithDeliveryRuler、WithObserver 以及 api/plugin 的 ObservationSink/Observer 平行旁路（将遥测分层审计下沉 features/telemetry 并统一走 PostCommitObserver），同步更新宿主接线、wechat-bot 与集成测试

## 边界与依赖

- 依赖：01-unidirectional-layers-and-state-ownership#01.101
- 被依赖方：04-subagent-kernel-isomorphism、06-coherence-and-ratchet-closure
- 接口面：api/plugin.NewFlow / Pipeline.JudgeCall / Pipeline.JudgeDelivery / assembly.WithPlugins
- 禁止：禁止保留已退役旁路选项或兼容垫片、禁止新增游离于 Material 端口闭表之外的插件钩子、禁止遗漏契约范例与红线注释同步
