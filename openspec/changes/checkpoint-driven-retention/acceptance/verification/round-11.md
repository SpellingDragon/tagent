# round-11 独立只读复审

verifier: 独立审查者 ≠实施者；只读
scope: 仅审 checkpoint-driven-retention 的 R41 四项：Go 静态门、doc_budget 候选树与门序、hot-log-bounds ADDED Scenario 文本、S5 台账状态；基线为 origin/main=ab894c51 与当前工作树，不重审已闭合产品设计。
inputs: 当前 proposal.md、design.md、tasks.md、specs/**、acceptance/claims.tsv；三域 proposal/design/tasks/specs/closure/derived；ORCHESTRATION.md 的 round-11 审核包络与 S5 台账；scripts/gates/check_doc_budget.py、test_check_doc_budget.py、doc_budget.json、lint.sh；scripts/comment_policy/main.go、baseline.json；acceptance/baseline/scripts/gates/doc_budget.json。
not-given: 历史 verification 报告正文、上一轮问询或主线程假设、产品代码行为与运行测试结果、实际 doc_budget 授权、W1–W4 实施结果、外来目录正文。

commands:
- `git rev-parse HEAD origin/main` exit=0；两者均为 ab894c510d54723135c2ac72e226e7552649cf55。
- `git status --short --branch` exit=0；只读核对当前工作树。
- `git diff --exit-code origin/main -- scripts/comment_policy/baseline.json scripts/gates/check_doc_budget.py scripts/gates/test_check_doc_budget.py scripts/gates/lint.sh` exit=0。
- `git ls-files -m -o --exclude-standard -- "*.go"` exit=0；当前列出 7 个已修改或未跟踪 Go 文件。
- `test -z "$(git ls-files -m -o --exclude-standard -- "*.go" | xargs gofmt -l)"` exit=0；当前候选格式输出为空。
- `bash -n scripts/gates/lint.sh` exit=0。
- comment_policy 扫描集静态探针 exit=0；baseline.dirs 与命令的 `.`、`examples/cli-host`、`examples/wechat-bot` 一致，counts 为空。
- doc_budget 候选链静态探针 exit=0；HEAD、tracked diff、本变更未跟踪文件、外来目录排除、F2/F4 同树、baseline 测量字段、raises 授权停点、禁删权威文档对冲均在场。
- Scenario 与 S5 台账静态探针 exit=0；ADDED Scenario 无“新增”，S5 记录 round-10 待 round-11、doc_budget 待用户明示且未授权停 ◉。
- `validate.sh review openspec/changes/checkpoint-driven-retention` exit=0。
- `validate.sh closure openspec/changes/checkpoint-driven-retention/changes/01-config-surface` exit=0。
- `validate.sh closure openspec/changes/checkpoint-driven-retention/changes/02-checkpoint-retention` exit=0。
- `validate.sh closure openspec/changes/checkpoint-driven-retention/changes/03-gates-and-specs` exit=0。
- `validate.sh claims openspec/changes/checkpoint-driven-retention s5` exit=0。
- `validate.sh verify openspec/changes/checkpoint-driven-retention s5` exit=1（round-11 落盘前，round-10 旧格式阻断）；round-11 落盘并规范字段后复跑 exit=0。
- `openspec validate checkpoint-driven-retention --strict` exit=0。
- 删除路径等价探针 exit=0；`git ls-files -m` 确实包含已删除跟踪路径，缺失路径上 gofmt exit=2、xargs 管道 exit=1，但命令替换只收到空 stdout，`test -z` exit=0。

audit-envelope: changed=ORCHESTRATION.md、一级 tasks.md/design.md、02 tasks.md 与 hot-log-bounds/spec.md、03 tasks.md;invariants=写 Go 叶格式与注释门可判定且归本叶、doc_budget 生效 baseline 与授权 raises 及同候选树门序、ADDED Scenario 无变更期“新增”叙述、S5 不冒充完成;exclusions=产品行为、运行测试、外来目录正文、实际授权、W1–W4 结果;probe-budget=Go 3/3、doc_budget 3/3、Scenario 与台账 2/3;stop=只审当前产物，不修复、不扩未列字段或威胁模型。

frontier:
r11 N1 blocker：不变量“写 Go 叶的格式门必须可判定”未闭合。证据：`/Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention/ORCHESTRATION.md:30` 的守卫只判断命令替换 stdout 是否为空；`/Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention/changes/01-config-surface/tasks.md:5` 明确删除已跟踪 Go 测试 `tests/integration/execution/long_context_fuse_test.go`。`git ls-files -m` 会把删除路径交给 gofmt；缺失路径使 gofmt 写 stderr 并 exit=2、xargs exit=1，而 stdout 为空，守卫仍 exit=0。当前 7 文件候选通过不能证明计划中的删除叶可判定。扫描集与 baseline 一致、门归各写 Go 叶而不压给 02.204/03.303 已通过。处置：守卫必须传播 git/xargs/gofmt 非零，并对删除路径显式排除或具名拒绝；保留写 Go 叶本叶修复归属。

observations: r11 O1：`verify s5` 的首次 exit=1 来自 round-10 报告缺新增结构字段，不是四项语义结论；未读取历史报告正文，范围外且不影响本包络判断，已处置为工具结构观察。

convergence: envelope-covered=yes;prior-root-causes=open;frontier=open;observations=disposed
verdict: 不放行

### Critical Files for Implementation
- /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention/ORCHESTRATION.md
- /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention/changes/01-config-surface/tasks.md
- /Users/pengweiye/Documents/codes/tagent/scripts/comment_policy/main.go
- /Users/pengweiye/Documents/codes/tagent/scripts/comment_policy/baseline.json
- /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention/changes/03-gates-and-specs/tasks.md
