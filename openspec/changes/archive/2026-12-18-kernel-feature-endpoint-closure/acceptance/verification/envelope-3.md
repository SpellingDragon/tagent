# 审核包络 r3（kernel-feature-endpoint-closure F 收尾独立终审，由 osmp 自动冻结）

- changed: memory/ledger, memory/search, memory/replay, runtime/checkpoint, runtime/task/approval, api/plugin, features/evolution/governance, features/telemetry, features/evolution/meditation, features/rl, runtime/agent, runtime/compress, tool/subagent, assembly/tools.go, assembly/subagent_tools_endpoint_test.go, api/config, assembly, cli, examples/contract/runtime_agent, golden/runtime/durable_truth.json, tests/integration, assembly/endpoint_gates_test.go, tests/integration/acceptance, golden/runtime, scripts/gates, examples/wechat-bot, examples/cli-host, docs, README.md
- invariants:
  - a 首日直译症状锚（`go test ./tests/integration/host -run '^(TestSymptomSubagentIsomorphicToolsAndObservation|TestSymptomCheckpointAtomicCutAndApprovalNoResurrection|TestSymptomThreeHooksHoldTicketAndZeroCompatAssembly|TestSymptomGracefulCloseDrainsWithoutAbortingOrHanging)$' -count=1 -v`）由首日红转绿且无被测模块 mock
  - b 契约条款 [C1], [C2], [C3], [C4], [C5], [C6], [C7], [C8], [C9], [C10] 正负锚、变异击杀与生产消费者闭环全部成立；全部注册 unjudged 反模式与边界条件无退化
  - c 架构禁止依赖边零违例、约束性注释全部登记见证、写面不越出 allowed_roots
  - d 必答一问（若全部 10 个叶任务与收尾门禁全绿完成，框架是否仍残留未接通的半截特性孤岛（subagent 多轮 continuationTable、rl 内核录制专口与特权预扫描）或旧特性专属配置节兼容糖（meditation/governance/telemetry/storage 与 schema_allowlist 例外）、子 Agent 委派是否仍静默剥离 exec/mcp_call/mcp_discover 工具或漏跑 FactObserver、并发提交与快照是否仍会撕裂切口或使已拒审批重启逆转复活、governance hold 是否仍会无单死锁、meditation 是否仍断路不启动反思、以及 Host.Close 是否仍会提前腰斩在途请求或死锁挂起？）实测回答为「不会」
- exclusions: 归档命令（openspec archive 属法定停点待用户明示）
- probe-budget: 只读验证与最小公共入口探针至多 8 条
- stop: 不变量 a-d 全部附带 exit 码实测凭据，frontier 为空且绑定 completion 报告 SHA-256
