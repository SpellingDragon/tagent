verifier: 独立只读审者（general-purpose 子代理，round-3，≠实施者，无对话历史）
scope: 审 checkpoint-driven-retention 规划对 ab894c51 的 round-2 十三项闭合与 Part B 七项；审阅期间（02:30 起）计划新增叶 01.103，仅抽查（ORCHESTRATION.md:73 已排 round-4）
inputs: openspec/changes/checkpoint-driven-retention/**（33 文件，以 02:35:03 版行号为准）；openspec/specs/config-hot-reload/spec.md；assembly/{host_reload,facts,run,request,age_fold,compress_consumer,summary_gist}.go、assembly/checkpoint_test.go；runtime/agent/{request_assembly,loop}.go；memory/replay/{age_plan,age_segments}.go、age_segments_test.go；scripts/gates/{check_window_bounds,test_check_window_bounds,check_doc_budget}.py；golden/runtime/window_bounds.json；tests/integration/retention/symptom_anchor_test.go
not-given: 对话历史、实施代码；症状锚与 python 门禁未跑（不在授权命令内）
commands:
- `go build ./...` → exit 0
- `go vet ./assembly ./runtime/agent ./memory/replay ./memory/ledger ./api/config` → exit 0
- `git grep -n …`（只读；含 `\b` 的模式在 Apple git 零匹配，去 `\b` 复查）→ exit 0
- `find -newer` / `stat` / `sed -n`（只读，核对计划文件改动时刻与行号）→ exit 0
frontier: 9 项未闭合
1. [高] 01.101 删 `FoldWindow.SummaryBudgetBytes` 后 `compress_consumer.go:328` 无值可传给 `summarizeProduct(…, budget)`（:358→:362/:367），预算终落 `assembly/summary_gist.go:36,45,69,112,159`，该文件不在任何叶写面；写面内唯一出路是写死字面量，违反 D7「不做控制」。伴生 `assembly/summary_gist_test.go`（15 处 `replay.DefaultAgeSummaryTextLimit`，:125-128 断言 gist ≤ 界）与 `memory/replay/age_segments_test.go` 三个钉界锚（`TestSymptomAnchorCompressionStaysBounded` :1280/:1302、`TestSymptomAnchorCompressionConverges` :1428/:1460、`TestHistorySummaryObeysThePlanBudget` :1544）未点名、不在 `-run` — 01 tasks.md:3；01 design.md:16 — fix: 写明 gist 界的处置，`summary_gist.go` 与三锚入 01.101 写面并入 `-run`。
2. [高] 02.201 删 `checkpointEvery`/`checkpointPeriod`（run.go:343-344）使 `assembly/checkpoint_test.go` 38 处（:47…:6795）与 `task_checkpoint_test.go:770-771` 不编译；节奏驱动测试（:44 `TestCheckpointEmittedAtCadenceAndFold`、:137、:231、:821、:1397）须改为显式 `Checkpoint()` 驱动——该文件锁给 02.203（ORCHESTRATION.md:46），02.201 写面只列"调用提交函数"的测试（ORCHESTRATION.md:17），`go vet ./assembly` 在白名单内不可绿 — fix: 两文件入 02.201 写面、锁持有者改 02.201（02.201→02.203 串行），处置扩到节奏驱动测试。
3. [中] `context_window` binding 档位：delta 承诺"存量会话按新窗口折叠"（01 specs/config-hot-reload/spec.md:5、:66-69；ORCHESTRATION.md:55），但 binding note 只是变更描述（host_reload.go:602-607），结构发布本就由指纹触发（fingerprint.go:78 已含 `context_window`），已登记会话窗口从不刷新（facts.go:733-736；`r.replays` 仅 request.go:536、run.go:2662、facts.go:640/651 写入），折叠判定读 `held.window`（age_fold.go:247）；01 design.md:15 明拒刷新机制，无叶无锚覆盖该场景 — fix: 三处改写为"新会话与重启后生效"，或在 01.101 补刷新并加锚。
4. [中] 01.102 伴生清单仍缺：`AccountRequestBudget`（导出，唯一非测试调用者 request_assembly.go:316；测试消费者 `assembly/request_test.go:540,627`、`runtime/agent/request_assembly_test.go:133-153`）、`textTokens` :492、`knownBudgetFace` :500 随 `budgetMessageTokens` 删除即死码，不在清单与残留 grep（01 tasks.md:4）；`BoundaryView.Sources` 门外零读者（loop.go:1030,1041、request_assembly.go:264-265），`assembly/request.go:928,932,1181,1183` 与九个 `BudgetFace*`、`boundaryDynamicPart.source`、`RequestBoundary.ProjectionBudget` 覆盖路径（唯一非零生产者 loop.go:1057）成只写结构 — fix: 逐个点名删除或写明保留读者，grep 增 `AccountRequestBudget|textTokens|knownBudgetFace|BudgetFace`。
5. [中] 02.204 夹具 `context_window: 64` 在预算门仍在时即门窗（`inputBudget`=64 token 对工具声明+提示），前置只列 02.203（tasks.md:46、design.md:34、ORCHESTRATION.md:20），早于 01.102 派发则每回合 `ErrRequestBudgetExceeded`、T1 因错误原因红；折叠次数不受装配上限影响（判定读投影 age_fold.go:171-184） — fix: 02.204 前置补 01.102。
6. [中] 02.203 漏第八个测试 `TestSegmentRotationIsDeterministic`（checkpoint_test.go:6017；`rotateAtCuts` :6063 设 `HotLogMaxBytes`，:6022 断言两切后两封段、:6045 读 `first[1]`），"除最新外全搬"必红且不在 `-run`；保留项的具体改写未写明：`TestSegmentRotationSealsAfterACutCommit` :6106 的 `!= 2` 须改 1、:6112 须复用运行的 `ArchiveRoot`（否则 :6120 读不到已归档首事实）；`TestHotLogPlateaus…` 的 no-archive 对照（:7151-7184）以 T1 症状为预期，无法保留 — 02 tasks.md:6 — fix: 第八测试入处置与 `-run`，三条改写写入任务行。
7. [低] round-2 #4 残留：proposal.md:34 仍列"会话关闭"，design.md:75 仍列"输入轮变化、关闭"；摘要预算归属陈旧：tasks.md:13、design.md:39、02 proposal.md:20 仍归 02.202；"六个旋钮/四条"：03 proposal.md:14,18、03 design.md:7 — fix: 对齐。
8. [低] 01 acceptance/closure.tsv:3 `TestBudgetReservesOutputAllowance`（request_test.go:895，钉预留余量）仍是 01.102 failure_anchor 且无处置；:4（01.103）e2e 与 failure 同为 `TestResponseCallCapFuse`，与 01 tasks.md:5 的 α⁻ 不一致 — fix: 换锚。
9. [低] 03.301"键集相对上一提交只减不增"（03 design.md:14）在 CI 无"上一提交"基线，先例 `doc_budget.json` 把基线存于 JSON 内（check_doc_budget.py:27,73）；`MaxToolIterations`/`MaxCallsPerResponse` 冻结基线只能置于 `bounds` 之外（置内即触"只减不增"且须 `raises`），`load_registry` 不校验多余顶层键、可行；checker docstring :8-12 与报错 :166/:172 仍写"replay window/budget gate"，不在 03.301 的 JSON-only grep 内 — fix: 写明基线存于 JSON，checker 文件入残留 grep。
verdict: 有保留

## round-2 十三项闭合核对

| # | 结论 | 证据 file:line |
|---|---|---|
| 1 | 闭合 | 01 tasks.md:3（写面补 `memory/replay/{age_plan,age_segments}.go`、`memory/ledger/{config,journal_kv,segment_store}_test.go`、`compress_consumer.go`，`-run` 含 `TestOpenTierRefusesArchiveRootEqualToPath`）；01 design.md:16；gist 分叉另见 frontier 1 |
| 2 | 闭合 | 02 tasks.md:5（两实现者 :282/:626，请求点 :199）；ORCHESTRATION.md:18 |
| 3 | 闭合 | 02 tasks.md:6（三删四改 + `./assembly` 四锚 `-run`）；ORCHESTRATION.md:19,46；第八测试见 frontier 6 |
| 4 | 部分闭合 | ORCHESTRATION.md:54、design.md:87、02 design.md:7、02 specs/session-checkpoint-material/spec.md:5 已收敛三类；残留 proposal.md:34、design.md:75 → frontier 7 |
| 5 | 部分闭合 | 档位已定：01 tasks.md:3、01 design.md:15、01 specs/config-hot-reload/spec.md:5；但 :5/:66-69 承诺存量会话刷新而代码与叶均无 → frontier 3 |
| 6 | 闭合 | 03 tasks.md:3（source 规则、测试、`classes.budget`、`output-limit.reason`，grep 增“预算门\|输入预算”）；03 design.md:20 |
| 7 | 部分闭合 | 01 tasks.md:4（清单改、去 `\b`、调用点 grep）；`AccountRequestBudget` 等未列 → frontier 4 |
| 8 | 部分闭合 | 01 tasks.md:3 注明 `TestMemoryDeclarationRefusesHalfAnArchiveConfig` 改写；01 closure.tsv:3 `TestBudgetReservesOutputAllowance` 未处置 → frontier 8 |
| 9 | 闭合 | 03 tasks.md:4（路径）、:3（:124-125 改名）、α⁻ grep `-- golden scripts/gates` |
| 10 | 闭合 | 03 tasks.md:5（写面含 `docs/upgrade-rollback-drill.md`；Purpose 注记按勘误） |
| 11 | 闭合 | 01 tasks.md:3（第二个 agent 补键；αᶜ 经 `MemoryPlanOf`） |
| 12 | 闭合 | 03 design.md:15；specs/orchestration/spec.md:5 |
| 13 | 闭合 | 03 tasks.md:5（CHANGELOG/OPERATION 回退前置；残留 grep 允许位） |

## 已核对无问题

- 01.102 所列伴生（`accountRequestCandidate`…`budgetToolCallOverheadTokens`、`hasSourceFace`、`inputBudget`、`gateOpen`）非测试消费者全部在 `runtime/agent/{request_assembly,loop}.go`，无 fuse 式活消费者。
- 摘要预算删后 `historySummaryOf` 无显式上界（design.md:95 用户裁定）；88MB 线性膨胀不复现：前一份摘要经 `historySummaryLine`（age_segments.go:615-617）坍缩为一行，单行 ≤ `mappedSummaryRunes`=120（facts.go:29）。❓ 单次折叠的摘要可逼近一带全部行且置于投影首位。
- 「配置热更维度矩阵」正文（主 spec :131-170）不点名两键，矩阵本体已删（org-hot-reload.md:168）；`org-hot-reload.md:45` 在 03.303 写面。
- binding 与 numeric 无双重应用：不存在 numeric 维度（config_change.go:56-76），现 note 已捆绑 CompressThreshold/KeepRecentTasks（host_reload.go:720-722），仅描述标签；01.101 残留 grep `-w ReplayWindow` 抓不到 ：720 的 `"replay_window"` 字面量。
- 02.202 请求点与源码一致（:188 廉价门、:199 判定）。
- 03.303 残留 grep 在 HEAD 的全部命中均在其写面内；03.302/03.303 所列门脚本与 golden 文件均存在。
- 03.301：改类后 `window`=`context_window`、`budget` 仅余 `max_tokens`，改写两条描述后四类自洽；`test_check_window_bounds.py:38` WINDOW 夹具携带旧 source（须随改），:124-125 `replay_window` 夹具已列；`window_bounds.json` 仅 checker 消费；三守护文件数值常量仅 `checkpoint.go:50,59` 与 `config.go:89-92` 字段，形态门对现状不误红。
- 01.103 抽查：长上下文符号的非测试消费者全部在其写面（api/config、assembly/host*.go、runtime/agent/{fuse,request_assembly}.go）；无 yaml 声明 `long_context_tokens`。
