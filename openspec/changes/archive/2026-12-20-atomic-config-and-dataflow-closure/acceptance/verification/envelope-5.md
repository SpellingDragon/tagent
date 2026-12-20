# 审核包络 r5（atomic-config-and-dataflow-closure F 收尾独立终审，由 osmp 自动冻结）

- changed: api/durable, api/event, memory/ledger, memory/replay, memory/search, runtime/checkpoint, runtime/delivery, runtime/query, runtime/state, resources/prompts, api/config, tool/exec, tool/file, tool/knowledge, api/plugin, runtime/task/approval, features/evolution/governance, runtime/agent, runtime/delivery/uniform_delivery_anchor_test.go, features/evolution/meditation, features/rl, features/telemetry, runtime/compress, api/document, assembly, cli, tool/subagent, examples/wechat-bot, examples/cli-host, examples/contract, tests/integration, golden/runtime/scenarios.json, docs, README.md, scripts/gates, golden/runtime, assembly/atomic_gates_test.go, runtime/task, examples/wechat-bot/.gitignore
- invariants:
  - a 首日直译症状锚（`go test ./tests/integration/host -run '^(TestSymptomFencedCommitNoABAResurrectionAndZeroBodyColdBoot|TestSymptomAtomicConfigSingleAnchorReadRootsAndBorrowedMCP|TestSymptomVerdictLatticeOrderIndependentHoldAndSessionFuse|TestSymptomMeditationDeliverToRLAttemptAndSinglePassTelemetry|TestSymptomStoreSearcherAdmissionAboveCapacityAndOrderedDrain)$' -count=1 -v`）由首日红转绿且无被测模块 mock
  - b 契约条款 [C1], [C2], [C3], [C4], [C5], [C6], [C7], [C8], [C9], [C10] 正负锚、变异击杀与生产消费者闭环全部成立；全部注册 unjudged 反模式与边界条件无退化
  - c 架构禁止依赖边零违例、约束性注释全部登记见证、写面不越出 allowed_roots
  - d 必答一问（全部 10 个叶任务与收尾门禁完成后，真实 YAML 宿主在异地 CWD 启动、投递/审批结算后停机重启（ABA 周期）、多根 file.read_roots 下调用 read_file、动态子 Agent 借用共享 MCP、顶层 approval 与 Agent 级 governance 组合触发 hold 并经公开句柄裁决重入、长会话 context_window 自动压缩、meditation deliver_to 反思投递与停机幂等、多 Agent 默认挂载 rl 采集 AttemptRecord 与持久化快照、telemetry 解码嵌套消息及单次事实观测、StoreSearcher 超过 maxEntries 候选准入、Run.Close 先排空子任务再拍全脏 Scope 快照以及门禁无测试自证豁免上，是否还会重现任何一处生产断路、状态复活、双轨二义配置或空绿漏检？）实测回答为「不会」
- exclusions: 归档命令（openspec archive 属法定停点待用户明示）
- probe-budget: 只读验证与最小公共入口探针至多 8 条
- stop: 不变量 a-d 全部附带 exit 码实测凭据，frontier 为空且绑定 completion 报告 SHA-256
