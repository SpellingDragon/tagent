# 审核包络 r2（kernel-feature-endpoint-closure S5 规划收口独立收敛复审，由 Ω 冻结）

- changed: openspec/changes/kernel-feature-endpoint-closure/plan.json（修复 round-1 阻塞项 F1/F2/F3 并吸纳观察项 O1-O4）及单向重编派生的 38 份多级规格文档、LOGICAL_PLAN.html 与首日直译症状总锚 tests/integration/host/endpoint_closure_symptom_test.go
- invariants:
  - a 用户原话与 S1 四项裁决逐条有明确承载叶且零静默收窄，剥离 runtime/agent.Capture 与 Loop.SetCapture 的写面完整覆盖根模块契约样例 examples/contract/runtime_agent（关闭 round-1 F2）
  - b 五域十叶的域级（01 → 02 → 04 → 03 → 05）与叶级波次依赖图（W1 01.101；W2 01.102 ∥ 02.201 ∥ 02.202；W3 04.401；W4 04.402；W5 03.301；W6 03.302；W7 05.501；W8 05.502）严格单向无环，W2 三路写面与 go list -test -deps 传递编译闭包两两完全正交零交集（关闭 round-1 F1），且每波结束全仓根模块可编译
  - c 状态主权与异常后置三态闭合，且吸纳 round-1 O1-O4 护栏（meditation 首次点火晚于 RestoreAll 与 Loop 就绪、Flow 调用链尾未兑现待审委托自动 fail-closed VerdictDeny 并在 combineFlows 同步合并、wechat-bot 测试内联旧配置节与 scenarios.json 4 条悬空锚同步收口、签字锁定首日症状总锚严禁被 05.501 修改）
  - d 架构组件端口 symbols、消费者锚、closure.tsv 与 derived.tsv 100% 指向仓内真实非测试生产源码与真实声明符号，且 05.502 与 C10 显式收紧 golden/runtime/architecture.json 中 tool/subagent→features/rl 与 features/evolution/governance→runtime/task/approval 两条反向 allow 边移入 forbidden（关闭 round-1 F3）
  - e C1-C10 承诺与 5 域 10 叶三锚双向闭合，机判 review/witness/comments/claims s5 全绿，首日直译症状总锚 tests/integration/host/endpoint_closure_symptom_test.go 零替身零禁词、在基线 main@cdd6306f 真实运行 4 个用例全部跑红（exit=1）且已跟踪非测试生产源码零改动
- exclusions: S6 各叶生产代码改写、各叶实现期红日志 C1..C9 与变异补丁 acceptance/mutations/C1.patch..C10.patch、以及归档 F4
- probe-budget: 4 类聚焦只读收敛探针（round-1 F1/F2/F3 根因关闭与 O1-O4 落位核验、validate.sh review/witness/comments/claims s5/wave 机判复验、W2 三路 go list -test -deps 正交实测、首日症状总锚 exit=1 与 git diff HEAD 零改动复核）
- stop: 不变量 a-e 全部附带实证凭据与机判 exit 记录，round-1 F1-F3 全部关闭，frontier 为空
