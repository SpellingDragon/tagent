# 审核包络 r2（atomic-config-and-dataflow-closure S5 规划收口独立收敛复审，由 Ω 冻结）

- changed: openspec/changes/atomic-config-and-dataflow-closure/plan.json（修复 round-1 F1–F4 并落位 O1–O4）、单向重编派生的顶层与五子域全部规格文档及 LOGICAL_PLAN.html（SEMANTIC_SHA256=1bb39446293e4b6fbb56c143d527fe2b12e6b8cd15c50baa22d9f9e987f2306e）、首日直译症状总锚 tests/integration/host/atomic_dataflow_symptom_test.go（含 acceptance/red/C10.txt）与历史报告 acceptance/verification/round-1.md
- invariants:
  - a 用户原话与 S1 全部边界裁决（1=A、2=A、3=B、优雅版 4 及全配置面/门禁闭环）逐条有明确承载叶且零静默收窄，round-1 F2（AgentSpec.MaxToolIterations 统一由 W1 02.201 物理删除，04.402 仅删除旧 hostAgent.MaxToolIterations）已根因关闭且 O3（保留 FileRef/FileKindPrompt/FileKindSkill 与 api/plugin.CombineFlows，回卷 clone.go#ToolRefs）已落位
  - b 五域十叶的域级依赖（02 -> 01 -> 03 -> 04 -> 05）与叶级 9 波次依赖图（W1: 02.201 ∥ 02.202；W2: 01.101；W3: 01.102；W4: 03.301；W5: 03.302；W6: 04.401；W7: 04.402；W8: 05.501；W9: 05.502）严格单向无环且顶层 design.md D2、子域 proposal.md、ORCHESTRATION.md 三方印证（round-1 F3 已根因关闭），W1 同波并发工单写面与 `go list -test -deps` 传递编译闭包两两零交集，round-1 F1（cli 纳入 04.402.touches 与 verify/C8.command 并同步移除 DiagnosticSwitches 引用）已根因关闭且 f_gates.allowed_roots 100% 覆盖全部 touches
  - c 状态主权与异常后置三态闭合：acceptance/closure.tsv 全部产品叶与 derived.tsv 5 条派生结构唯一真源重建关系闭合，round-1 O2（保持 durable.FactStore.Append 原签名稳定、新增 AppendCommitted 返回已分配帧头）与 O4（05.501 对齐 durable_truth.json 中 features/rl 排他目录锁登记，05.502 复核 cmd/bench-bridge WithApprover 与三值格审批一致）已精确落位
  - d 架构组件全部既有端口符号（含 round-1 F4 修正后的 runtime_agent.IsomorphicKernelLoopPort 符号 NewLoop）、10 叶消费者锚、closure.tsv 与 derived.tsv 全部指向仓内真实非测试生产源码与真实声明符号，round-1 O1（05.501 将 resources 移出 architecture.json scope.exclude_dir_names 并登记 resources/prompts，02.201 修正 config.go 包头注释）已落位且 forbidden_edges 零未处理冲突
  - e C1-C10 承诺与 5 域 10 叶三锚双向闭合，review/witness/comments/claims s5/wave/osmp status 机器门禁全部 exit=0，首日直译症状总锚 tests/integration/host/atomic_dataflow_symptom_test.go 零被测模块替身、零未登记规范约束词注释、在基线 main@8588185c 真实运行 5 个用例全部跑红（与在档 acceptance/red/C10.txt 一致）且已跟踪非测试生产源码保持 100% 零改动
- exclusions: S6 各叶生产代码改写、各叶实现期红日志 C1..C9 与变异补丁 acceptance/mutations/C1.patch..C10.patch、安全禁区 examples/wechat-bot/.wechat-config/data（全程严禁访问）、以及法定停点 osmp sign 与归档 F4
- probe-budget: 5 类只读收敛复审探针（round-1 F1-F4 根因关闭与 O1-O4 落位逐行核验、W1-W9 拓扑三方印证与 W1 并发编译闭包正交实测、全仓破坏性符号级联引用与 touches 白名单复核、机器门禁 review/witness/comments/claims s5/wave/osmp status 复验、首日直译症状总锚真实必红与零生产改动核验）
- stop: 不变量 a-e 全部附带实证凭据与机判 exit 码记录，round-1 全部根因确认关闭且无新引入阻塞缺陷，frontier 为空
