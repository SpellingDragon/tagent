# Design: 05-core-and-feature-modules-reassembly

在 04.401 冻结 runtime/{state,task,task/approval,agent} 后，05.501（runtime/{delivery,compress,query}）、05.502（features/{telemetry,evolution/governance,evolution/meditation}）、05.503（features/rl + bench/*）与 04.402（tool/*）四张工单的写面及未冻结 Go 编译传递闭包均完全正交，实现四路同波并发重装；标准选装 Module 注册名固定为 delivery、compress、approval、governance（with 支持 risk_rules/budget）、meditation（with 支持 interval/min_gap/prompt_file/deliver_to）、telemetry、rl。

- `05.501` 触碰集：`runtime/compress`, `runtime/delivery`, `runtime/delivery/dispatch.go`, `runtime/delivery/uniform_delivery_anchor_test.go`, `runtime/query`
- `05.502` 触碰集：`features/evolution/governance`, `features/evolution/meditation`, `features/evolution/meditation/meditation_module_anchor_test.go`, `features/evolution/meditation/reflection.go`, `features/telemetry`
- `05.503` 触碰集：`bench`, `features/rl`, `features/rl/capture.go`, `features/rl/rl_module_anchor_test.go`, `features/rl/sample`
