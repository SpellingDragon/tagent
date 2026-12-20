# Proposal: 05-gates-hosts-and-symptom-closure

## Why

M5: 双示例宿主原子化配置先行迁移、无自证死生产者/陈旧边零例外门禁压轴收口与全症状总锚红转绿：先将 examples/wechat-bot（tagent.yaml/tagent.rl.yaml 与 wechat-bot 宿主源码删 read_root、去双轨 approval_* 与幽灵提示词并改接 host.Approvals()）、examples/cli-host、examples/contract 及现有集成测试全面迁移对齐原子化新配置并更新架构与门禁文档；再压轴加固 scripts/gates/check_dead_producers.py、scripts/gates/check_runtime_architecture.py、scripts/gates/check_feature_boundary.py、scripts/gates/check_plugin_mounting.py 并收紧 golden/runtime/{architecture.json,schema_allowlist.json,durable_truth.json}，统验全部 5 条首日直译症状总锚由红转绿并确保三模块 -race 与 lint.sh 一次全绿

## What Changes

- `05.501`：将 examples/wechat-bot/tagent.yaml、tagent.rl.yaml、wechat*.go 及 cmd/bench-bridge/main.go 全面迁移至原子化全可选配置与三值格审批（采用裸工具名与 {agent} 委派简写、物理移除 tagent.yaml:157 的 read_root、幽灵 USER.md/TOOLS.md 与 app.wechat 双轨 approval_enabled/approval_dir/approval_ttl_minutes 并改接 host.Approvals() 唯一账本，复核 WithApprover 桥接行为一致，更正全部失实注释），同步对齐 examples/cli-host、examples/contract、tests/integration 下其余集成测试 fixture 与 Diagnostics(ctx, filter) 双参调用点、golden/runtime/scenarios.json 及 docs/{ARCHITECTURE.md,LINT_AND_CI.md,adr/0009-feature-endpoint-and-pure-three-hooks.md}、README.md（严禁改动已签字锁定的 tests/integration/host/atomic_dataflow_symptom_test.go）
- `05.502`：在双示例宿主与测试已完成原子化迁移后压轴加固全套静态门禁与注册表：加固 scripts/gates/check_dead_producers.py（修复父目录扫描吞并子包的缺陷，严禁非导出函数由任何 _test.go 自证或异包同名 token 误救——必须从本包存活导出根/接口/文件级注册表在纯本包生产代码中可达，要求跨包导出消费者真实 import 目标包并按同包接收者类型消歧同名方法，内置识别或按规范登记 MarshalJSON/UnmarshalJSON/MarshalYAML/UnmarshalYAML/MarshalText/UnmarshalText/Error/String/Unwrap 及外部框架隐式接口方法，附正反自测）；加固 scripts/gates/check_runtime_architecture.py 对 golden/runtime/architecture.json 中非 root_package 子包无真实生产 import 对应的陈旧 allow 边判红并全量清零子包陈旧 allow 边（同步将 "resources" 移出 scope.exclude_dir_names，在 packages/edges 与 assembly.allow 注册表中移除已删 api/document、登记 resources/prompts 及 api/config/assembly/meditation 等指向 resources/prompts 的全部真实生产 allow 边）；同步适配 scripts/gates/{check_feature_boundary.py,check_plugin_mounting.py} 与 golden/runtime/architecture.json#mounting 对齐移除 assembly/host_document.go 后的单一真源 api/config 声明与 assembly 挂载路径；收紧 golden/runtime/schema_allowlist.json（加入 max_calls_per_response，移除 read_root 与 max_tool_iterations，保持 exceptions 为空）与 durable_truth.json（对齐 features/rl 排他目录锁持久化文件登记），在严禁改动已签字锁定的 tests/integration/host/atomic_dataflow_symptom_test.go 前提下统验全部 5 条首日直译症状总锚由红转绿并确保三模块 -race 与 lint.sh 一次全绿封顶

## 边界与依赖

- 依赖：无
- 被依赖方：无
- 接口面：examples/wechat-bot；examples/cli-host；scripts/gates/{check_dead_producers.py,check_runtime_architecture.py,check_schema_allowlist.py,check_feature_boundary.py,check_plugin_mounting.py}；golden/runtime/*.json
- 禁止：禁止修改已签字锁定的首日直译症状测试函数体（atomic_dataflow_symptom_test.go）；禁止在守卫注册表引入任何例外条目；禁止在 _test.go 中为非导出死代码保留自证免死金牌
