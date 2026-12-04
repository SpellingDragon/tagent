verifier: 独立只读审者（general-purpose 子代理，round-2，≠实施者，无对话历史）
scope: 审 checkpoint-driven-retention 规划全量（30 文件）对 ab894c51 的 round-1 十三项闭合与新增缺陷：叶写面/验证可绿性、SessionFolds 扩展、OpenTier 中间态、MemoryPlanOf 派生、window_bounds 改类、delta 标题、claims、触发集真实性
inputs: openspec/changes/checkpoint-driven-retention/**；openspec/specs/{10 capability}/spec.md；assembly/{age_fold,compress_consumer,checkpoint,facts,run,request,host_reload,plugin_catalog,skeleton_assert}.go 及 *_test.go；runtime/agent/{request_assembly,loop,fuse}.go；memory/ledger/{config,journal_kv,archive}.go 及 *_test.go；memory/replay/{age_plan,age_segments}.go；api/config/{config,decode,fingerprint}.go；scripts/gates/{check_window_bounds,test_check_window_bounds,check_product_surface,check_event_integrity_mutations}.py、scripts/gates/lint.sh；golden/runtime/window_bounds.json；examples/wechat-bot/tagent.yaml
not-given: 对话历史、实施代码、02.200 红日志、tests/integration/retention/（按要求未读）
commands:
- `go build ./...` → exit 0
- `go vet ./assembly ./memory/ledger ./memory/replay ./runtime/agent ./api/config` → exit 0
- `python3 scripts/gates/check_window_bounds.py` → exit 0
- `python3 scripts/gates/test_check_window_bounds.py` → 10/10 PASS（exit 未报：子代理原文未写退出码；编排者复跑记入 ORCHESTRATION 台账 R4）
- `openspec validate checkpoint-driven-retention --strict --no-interactive` → exit 0（valid）
- `git grep` / `grep -F -x`（标题对主 spec）/ `sed -n`（只读）→ exit 0
frontier: 13 项未闭合
1. [高] 01.101 验证在其写面内不可绿：残留 grep `HotLogMaxBytes|ArchiveMaxAge|SummaryBudgetBytes -- '*.go'` 零命中且 `go test ./memory/ledger` 须编译，但需改 `memory/ledger/config_test.go:38-84,124-130`（`TestOpenTierRefusesHalfArchiveConfig`）、`journal_kv_test.go:1197`、`segment_store_test.go:170,246`，`memory/replay/age_plan.go:84-87`、`age_segments.go:426`、`age_segments_test.go` 与 `assembly/compress_consumer.go:302,328`（后三者属 02.202 写面；`FoldWindow.SummaryBudgetBytes` 一删即编译失败）；C6 锚 `TestOpenTierRefusesArchiveRootEqualToPath` 亦无处落笔 — ORCHESTRATION.md:14,18,44；01 tasks.md:3 — fix: 01.101 写面补 `memory/ledger/*_test.go` 与 `compress_consumer.go` 预算传参（或该字段整段移交 02.202 并把 grep 限定 01.101 写面）。
2. [中] 02.202 接口级联漏项：`tests/integration/host/compress_pipeline_test.go:282` `foldFace` 实现 `SessionFolds` 并在 :330 传入 `NewAgeFoldPlugin`，`assembly/facts_test.go:626` `foldJudgeFace` 同类，均不“引用被删符号”；另 `ObserveCommit` 有两处 `Triggered`（`age_fold.go:188` 廉价门、:199 判定），“在 `Triggered` 后”未指明 — 02 tasks.md:5 — fix: 写面明列两测试，请求点写明在 :199 之后。
3. [中] 02.203 删两探针，消费者在 `assembly/checkpoint_test.go:6128-6873`（`TestHotLogBudgetRequestsEarlierCut`、`TestHotLogOverBudgetStandsBelowTheStructuralFloor`、`TestQuietPointUnreachableToleratesOverBudget`、`TestHotLogPlateausAcrossGenerationsAndOldFactsStayReadable`、`TestCommitCutDrivesArchiveAndShrink`、`TestSegmentRotationSealsAfterACutCommit`、`TestRecoveryEntriesPreserveStateAndObligations`）：接口断言式调用，删后编译过而运行必红，02.203 `-run` 只跑 `./memory/ledger`；`TestCommitCutDrivesArchiveAndShrink` 还是 log-archival MODIFIED 的具名锚（02 specs/log-archival/spec.md:52） — ORCHESTRATION.md:18 — fix: 02.203 写面补 `assembly/checkpoint_test.go`，该锚入 `-run`。
4. [中] 触发集“输入轮变化”“会话关闭”在代码中不存在：`requestSessionCheckpoint` 唯一调用点 `assembly/facts.go:179`（压缩产物），会话关闭无调用点（`checkpoint.go:688` 仅注释）；`facts.go:55` 又把每条已提交事实定义为一个输入轮——MODIFIED 条款把二者列为触发事件，02.201“filer 只响应…输入轮变化”若照做即与 T3 相反 — 02 specs/session-checkpoint-material/spec.md:5,19；design.md:85 — fix: 从 MODIFIED、02.201/02.200、C2、T3 措辞删去“输入轮变化”（及无调用点的“会话关闭”），或给出精确事件定义与现有调用点。
5. [中] `context_window` 接任折叠分母后的热更归属未定：`replay_window` 原在 binding 变更清单（`host_reload.go:720`，变更即结构发布），`context_window` 为纯数值热参；会话窗口在 attach 时捕获（`facts.go:730`、`run.go:2763`），纯数值热更不刷新存量会话，01 delta「压缩参数同代快照」场景（:66-69）与「仅改 context_window 不必重建 generation」（:22-24）不可同时成立 — fix: 01.101 写明择一（并入 binding note，或补活会话窗口刷新）并同步 delta。
6. [中] 03.301 `provider-window` 改类 `window` 撞现行规则：`check_window_bounds.py:165` 强制 window 类 `source == "external: the model window"`（`test_check_window_bounds.py:38` 同钉），而 D7 明言 `context_window` 不是模型窗口；`classes.budget` 仍称其“请求预算门窗口”、`output-limit.reason` 仍写“从输入预算扣除”，03.301 grep 不覆盖 — window_bounds.json:8,38 — fix: 写明改写 source 规则与 docstring，重写两条描述并把“预算门”纳入 grep。
7. [中] 01.102 伴生清单错位：`budgetMessageOverheadTokens` 有活消费者 `runtime/agent/fuse.go:70`（长上下文熔断，不在写面），真正单消费者伴生 `budgetMessageTokens`（`request_assembly.go:469`）反未列；“以删后 `go vet` 零未使用为准”不成立（go vet 与编译器均不报包级未使用函数/常量，lint.sh 无 staticcheck）；grep 中 `\b` 在 Apple Git 2.39.5 实测不匹配（`'\bw\.MaxTokens\b' -- assembly/age_fold.go` 零命中，去 `\b` 命中 :53） — 01 tasks.md:4 — fix: 清单改 `budgetMessageTokens`/`budgetToolCallOverheadTokens`，判据改调用点 grep 为零，去 `\b`。
8. [低] 01 closure.tsv 锚陈旧：01.101 e2e_anchor `TestMemoryDeclarationRefusesHalfAnArchiveConfig`（run_test.go:1583，钉半声明规则；`-run` 的 `TestMemoryDeclaration` 会跑到它）、01.102 failure_anchor `TestBudgetReservesOutputAllowance`（钉预留余量拒发）均为退役语义 — 01 acceptance/closure.tsv:2-3 — fix: 换新锚或注明改写。
9. [低] 03.302 路径与内容失实：`golden/runtime/product_surface_baseline.json` 不存在，实为 `scripts/gates/product_surface_baseline.json`（`check_product_surface.py:31`），且不含任何被删字段（0 命中）；α⁻“仅剩拒绝词表”无对应设计，`test_check_window_bounds.py:124-125` 的 `replay_window` 夹具会被 `-- golden scripts/gates` 命中 — ORCHESTRATION.md:21；03 tasks.md:4 — fix: 改路径、删“删对应公开字段”，03.301 改夹具名。
10. [低] 03.303 残留 grep 命中写面外或非勘误位：`config-hot-reload/spec.md:5`（Purpose 复核注记）、`docs/upgrade-rollback-drill.md`（1 处） — 03 tasks.md:5 — fix: 写面补后者，前者按现文直接改写。
11. [低] `tagent.yaml:193-195` 第二个声明 memory 的 agent 无 `context_window`，01.101 新规则下 Boot 即拒；αᶜ 只经 `loadHostDocument` 不经 `MemoryPlanOf`，抓不到 — fix: 任务行写明补键，αᶜ 加 `MemoryPlanOf` 断言。
12. [低] 形态门范围：`AgentSpec` 嵌套段已有未登记数值旋钮（`final_round.max_rounds/budget_seconds/timeout_seconds`、`meditation.interval`、`monitor.*duration`），冻结基线只列两个字段，顶层扫描可被嵌套层绕过，与 orchestration「唯一登记表」不符 — 03 design.md:15；orchestration spec:5 — fix: 写明只及顶层并收窄 spec，或基线纳入嵌套字段。
13. [低] REMOVED [C6] 连带删去回退契约（已归档根回退须保留归档声明）而无继任陈述：新构建默认归档后回退旧构建且不声明两键，归档键静默不可读 — 02 specs/hot-log-bounds/spec.md:9-13 — fix: CHANGELOG/OPERATION 写明回退前置或新 ADDED 保留一句。
verdict: 有保留

## round-1 十三项闭合核对

| # | 结论 | 证据 file:line |
|---|---|---|
| 1 | 闭合 | ORCHESTRATION.md:14；01 design.md:14；`FoldWindow.MaxTokens` 非测试读者 9 处均在写面（`run.go:3355` 未点名但在 `run.go` 内） |
| 2 | 部分 | 01 tasks.md:4（grep 改 `\.WithBudget\(`、限定路径 ✓）；伴生清单与 vet 判据 → frontier 7 |
| 3 | 闭合 | 03 tasks.md:3、03 design.md:14-18（八条登记、改类、guarded_files、冻结基线）；source 规则冲突 → frontier 6 |
| 4 | 闭合 | 03 design.md:24-39（十 capability 处置清单）；20 个 MODIFIED/REMOVED 标题在主 spec 逐字命中；Purpose 注记残留 → frontier 10 |
| 5 | 闭合 | 02 design.md:8、02 tasks.md:5、design.md:84（`SessionFolds` 新增 `RequestCheckpoint`，`ageFoldSessions` 经 `agentOfSessionLocked`；锁序无嵌套，`IsComplete` 对 agent 映射会话成立）；级联漏项 → frontier 2 |
| 6 | 闭合 | 01 design.md:12、01 tasks.md:3；实测 `journal_kv.go:595` cut 分支受 `hotLogMaxBytes > 0` 把门、`:499` 零预算早返回，01.101→02.203 间无封段无搬迁；写面缺口 → frontier 1 |
| 7 | 闭合 | 01 tasks.md:3（两个 tier 来源）；`run.go:3523` DeepEqual 对同 path 派生值相等，无冲突 |
| 8 | 闭合 | claims.tsv:7（C6 → 01.101）；01 tasks.md:3 `-run` 含该锚；02 specs/hot-log-bounds/spec.md:45-48 |
| 9 | 闭合 | 03 tasks.md:4（删 `MUT-DOD-P8-fixed-budget`；源 `check_event_integrity_mutations.py:1119-1148`） |
| 10 | 闭合 | 01 specs/request-budget-accounting/spec.md:13,20-23；01 design.md:11 |
| 11 | 闭合 | 02 tasks.md:6（grep 限 `memory/ledger/*.go` 非测试）；同类缺陷移至 01.101 → frontier 1 |
| 12 | 部分 | 02 design.md:30、02 tasks.md:3,7、design.md:87、01 tasks.md:3（rl.yaml:87）✓；01 closure.tsv:2-3 两锚未换 → frontier 8 |
| 13 | 闭合 | 02 tasks.md:4（合并提交函数） |

## 已核对无问题

- 26 个 delta 标题：20 个 MODIFIED/REMOVED 在主 spec 逐字存在（含 ` [C1]`/`（02.206）` 尾标），6 个 ADDED 均未预存；`openspec validate --strict` valid。
- `[C1]`–`[C10]` 全部登记；各 pending 行的 leaf 存在、锚在对应叶 `-run`；C5（派生）与 C6（门）同引一条款，断言不冲突。
- `SessionFolds` 实现者穷举：`ageFoldSessions`（age_fold.go:218）、`demoFolds`（SessionFolds_example.go:15）、`foldJudgeFace`（facts_test.go:626）、`foldFace`（compress_pipeline_test.go:274）；`ObserveCommit` 调用链不持 `r.mu`（`SessionOf`:226、`fileCompressRequest`:281 自行加解锁），`requestSessionCheckpoint`（checkpoint.go:699）非阻塞。
- `OpenTier` 放宽后零预算 + 非空归档根可开档：`convergeArchiveStructure`（archive.go:645-651）容忍无 manifest；`maintainAfterCutLocked` 在该区间无触发点。
- 01.102 残留 grep 范围内非测试命中仅 `request.go:842`；governance/RL/host_capture 在范围外；被删预算符号在 `assembly`、`runtime/agent` 之外零引用。
- `CheckpointCommitInterval|CheckpointPeriod|commitFact*|checkpointEvery|checkpointPeriod` 仅在 `assembly/` 内；`cutRequested`/`hotOverBudget` 在 `memory/ledger` 之外仅 checkpoint.go 及其测试。
- 03.303 文档残留（`docs/wiki/platform/{platform-subsystems,org-hot-reload}.md`、`docs/wiki/agent/event-flow.md`、`docs/GLOSSARY.md`、`docs/OPERATION.md`、`CHANGELOG.md`、`examples/wechat-bot/README.md`、`docs/api/**`）均在写面内；`tagent.yaml` 五处注释归 01.101。
- 引用行号抽查一致：`age_fold.go:74/144`、`compress_consumer.go:629`、`journal_kv.go:594`、`run.go:3544`、`checkpoint.go:1348/1453`、`request.go:614/842/1200`、`plugin_catalog.go:194`、`ledger/config.go:327`、`host_reload.go:720`。
- `guarded_files` 三文件现行数值常量仅 `CheckpointCommitInterval`/`CheckpointPeriod`（待删），其余为字符串常量，形态门对现状不会误红。
- 审查期间未写入任何文件；`tests/integration/retention/` 未读。
