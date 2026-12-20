# Design: 05-gates-hosts-and-symptom-closure

先将 examples/wechat-bot（tagent.yaml/tagent.rl.yaml 与 wechat-bot 宿主源码删 read_root、去双轨 approval_* 与幽灵提示词并改接 host.Approvals()）、examples/cli-host、examples/contract 及现有集成测试全面迁移对齐原子化新配置并更新架构与门禁文档；再压轴加固 scripts/gates/check_dead_producers.py、scripts/gates/check_runtime_architecture.py、scripts/gates/check_feature_boundary.py、scripts/gates/check_plugin_mounting.py 并收紧 golden/runtime/{architecture.json,schema_allowlist.json,durable_truth.json}，统验全部 5 条首日直译症状总锚由红转绿并确保三模块 -race 与 lint.sh 一次全绿

- `05.501` 触碰集：`examples/wechat-bot`, `examples/cli-host`, `examples/contract`, `tests/integration`, `golden/runtime/scenarios.json`, `docs`, `README.md`
- `05.502` 触碰集：`scripts/gates`, `golden/runtime`, `assembly/atomic_gates_test.go`, `features/evolution/governance`, `features/evolution/meditation`, `features/rl`, `features/telemetry`, `memory/replay`, `memory/search`, `runtime/agent`, `runtime/query`, `runtime/state`, `runtime/task`, `tool/file`, `examples/wechat-bot/.gitignore`
