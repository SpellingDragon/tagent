# gates-hosts-and-symptom-closure：05-gates-hosts-and-symptom-closure

#### Scenario: 双示例宿主、契约样例与集成测试迁移至原子化全可选配置并清理双轨审批与失实注释 [C9]
- 当 在任意工作目录加载迁移后的 examples/wechat-bot/tagent.yaml 与 tagent.rl.yaml（移除 read_root、幽灵提示词与双轨 approval_*，接入 host.Approvals() 并复核 bench-bridge WithApprover）、运行 examples/cli-host、编译 examples/contract 及执行验收场景合同 scenarios.json 校验
- 则 双示例宿主、契约样例、集成测试 Diagnostics 双参调用点与验收场景合同 scenarios.json AST 校验全部通过，配置与源码零废弃键与零失实注释残留

#### Scenario: 零测试自证死生产者与非根子包陈旧边门禁压轴收口、schema_allowlist/plugin_mounting 单一真源对齐并统验全部 5 条首日直译症状总锚红转绿 [C10]
- 当 在宿主与测试已完成原子化迁移的全仓上，向死生产者门禁输入仅被 _test.go 调用的非导出函数或同名死接收者方法、向架构门禁输入非 root_package 子包无真实生产 import 的陈旧 allow 边，并执行收紧后的全套静态/竞态门禁与全部 5 条首日直译症状总锚
- 则 门禁精确检出仅测试引用非导出死函数、同名死接收者方法与非根子包陈旧 allow 边并判红，收紧后的 architecture.json / schema_allowlist.json（零例外）/ durable_truth.json、三模块 -race、lint.sh 与全部 5 条首日直译症状总锚一次 100% 全绿通过
