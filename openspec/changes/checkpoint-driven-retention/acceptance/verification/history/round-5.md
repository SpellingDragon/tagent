verifier: 独立只读审者（general-purpose 子代理，round-5，≠实施者，无对话历史）
scope: 审 checkpoint-driven-retention 规划对 round-4 七项的闭合，与派发前收敛扫描（跨叶写面/锚/`-run`/claims 一致性、T1/T3 夹具切面计数、delta 标题、其余阻断项）
inputs: openspec/changes/checkpoint-driven-retention/**（40 文件，未入库；以 03:09 工作区快照行号为准——审查期间 03:05–03:06 被并行改动：新增叶 01.104 与 claims C12）；tests/integration/retention/symptom_anchor_test.go；assembly/{checkpoint,facts,compress_consumer,age_fold,request,host_reload,plugin_catalog}.go 及测试；memory/ledger/config.go；runtime/agent/fuse.go；runtime/state/durable.go；memory/replay/age_segments{,_test}.go；golden/runtime/window_bounds.json；scripts/gates/{check_window_bounds,lint}.py/.sh；openspec/specs/**（HEAD 与工作区各比一次）
not-given: 对话历史、实施代码；任何测试、python 门禁与 `openspec validate` 均未运行；01.104 为新增面，仅核跨叶一致性，未审其设计取舍
commands:
- `git rev-parse --short HEAD && git status --short` → exit 0
- `find / wc -l / grep -rn / awk / sed -n / stat`（只读计划与源码行）→ exit 0
- `git grep -n/-c/-l`（被删符号、提交函数调用方、锚测试 `^func Name(`）→ exit 0
- python3 比对 delta 标题（工作区主 spec 与 `git show HEAD:` 各一次）→ exit 0
- `go build ./...` → exit 0
- `go vet ./tests/integration/retention ./assembly ./memory/ledger ./memory/replay ./api/config ./runtime/agent` → exit 0
frontier: 7 项未闭合
1. [中] 02.201 合并提交函数须改全部调用方，其泛化写面与三个可并发叶同文件相交：`assembly/age_fold.go:294`、`facts_test.go:1664-1823`（02.202 写面）、`request.go:335`（01.102）、`host_reload.go:317`（01.103）；01.104 又与 02.201 同写 `facts.go`、`plugin_catalog.go`；四者前置均止于 01.101/01.102，锁表（ORCH:41-51）无条目，而 tasks.md:54 明文“02.201 与 02.202 触碰集零相交，可并发”且括注仍把 `compress_consumer.go`/`memory/replay` 归 02.202 — evidence: assembly/age_fold.go:294；02 tasks.md:4 残留 grep 要求 `commitFactChecked` 零命中 — fix: 02.201 前置补 02.202、01.103、01.104（或把上述四文件的改名点归各叶），删 tasks.md:54 的并发声明。
2. [中] 02.204 前置缺 02.201：其验证含 `^TestSymptomAnchorNoFoldNoCheckpoint$`（T3，36s 内零新 checkpoint），节奏未删则 30s 周期必落 run 级切面而红；关键路径与前置表均不含 02.201 — evidence: ORCH:5,21；design.md:35,62（T3 承载叶记为 02.201）；tasks.md:49；symptom_anchor_test.go:73-80 — fix: 02.204 前置补 02.201。
3. [中] 四个 delta 标题只存在于工作区未提交的前置归档产物，HEAD `ab894c51` 无此 Requirement：`config-hot-reload`「远端声明必显式 context_window」(MODIFIED)、`code-documentation`「预算契约文档同步」(MODIFIED)、`orchestration`「预算门唯一来源（乙）的编排守护」「预算归位 rename 与注册表同原子单」(REMOVED) — evidence: `git status`：` M` openspec/specs/{config-hot-reload,code-documentation,orchestration}/spec.md、`??` changes/archive/2026-11-27-config-surface-normalization；D1 基线声明 design.md:5；F1 diff 对账 tasks.md:58 — fix: 派发前单独提交前置归档产物，使 HEAD 即计划所称基线。
4. [低] 01.104 入表后的残留：ORCH:5 仍“10 个实施叶”（现 11）；03.303 前置（ORCH:24、tasks.md:52）未列 01.104 而 config-hot-reload delta:69 的承诺由它落地；01 tasks.md:3 仍写“纯数值热更不刷新存量会话”，与 R8 及 spec.md:69 字面相反 — fix: 计数、前置、措辞三处对齐。
5. [低] 一级 tasks.md:48 仍“改写 `assembly/checkpoint_test.go` 七个探针测试”，与 02 tasks.md:6“八个、删四改四”不一致；ORCH:20 02.203 前置栏只列 01.101，括注与锁表 :48 要求在 02.201 之后 — fix: 改“八个”，前置栏补 02.201。
6. [低] 锚可绿性：02.204 的 α⁻ `TestArchivedRootWithoutDeclarationDoesNotServeArchivedKeys` 不在该叶 `-run` 内；02.201/02.202/02.203 的七个 α 测试 HEAD 均无 `^func`，叶行未写“新增”；03.301 残留 grep 模式 `summary_budget` 不命中驼峰条目 `DefaultSummaryBudgetBytes`、`DefaultAgeSummaryTextLimit`（checker 的 stale-constant 案例可补偿）— evidence: memory/ledger/archive_read_test.go:99；02 tasks.md:4-7；golden/runtime/window_bounds.json `bounds` 键 — fix: `-run` 补 α⁻ 名、叶行标“新增”、grep 模式补 `SummaryBudgetBytes|AgeSummaryTextLimit`。
7. [低] delta 场景前提与“封段后立即维护、除最新外全搬”不合：hot-log-bounds delta:28“热卷已有两个封段，第三个 checkpoint 批落链”、log-archival delta:45/52“第三个…写出非空 manifest”——第二个批后热卷只剩一个封段且 manifest 已非空；另 03.303 的 CHANGELOG 要点未点名审批摘要删 `threshold`/`prompt_tokens` — fix: WHEN 改为第二个批或改述为不变量；CHANGELOG 补该条。
verdict: 有保留

## round-4 七项闭合核对

| # | 结论 | 证据 file:line |
|---|---|---|
| 1 | 闭合 | 01 tasks.md:5（`batchDoc` 删 `Threshold`/`PromptTokens`、reason 改写、两保留测试入写面）；01 acceptance/closure.tsv:4 post_disk；CHANGELOG 条目未落 → frontier 7 |
| 2 | 闭合 | 01 tasks.md:3（锚改三条、`TestHistorySummaryObeysThePlanBudget` 与两枚 gist 钉测删除、`-run` 含 `TestSymptomAnchorCompressionStaysBounded\|TestBandSummary`）；memory/replay/age_segments.go:611-617 单条按键引用行可断言；`TestBandSummary*` 另四枚保留（summary_gist_test.go:70,102,501,536） |
| 3 | 闭合 | 02 specs/session-checkpoint-material/spec.md:22-25（结果句）；design.md:88；02 design.md:7；与 checkpoint.go:837-842、runtime/state/durable.go:440-444 相符 |
| 4 | 闭合 | 01 acceptance/closure.tsv:3（failure→`TestSymptomAnchorUnifiedRequestBudget`，既有 host_delivery_test.go:1972）、:4（failure→`TestStormPropagationFuse`，既有 ：72） |
| 5 | 部分闭合 | ORCH:21,47,57 已对齐；design.md:40、02 proposal.md:20-21、design.md:34 已改；tasks.md:48“七个”残留 → frontier 5 |
| 6 | 闭合 | 02 tasks.md:4（`TestCheckpointFollowsTheFoldThatDropsMaterial` 整测删除；`TestQuietPointUnreachableToleratesOverBudget` 02.201 改到可编译、02.203 删） |
| 7 | 闭合 | 03 design.md:14,33,42；03 tasks.md:5（勘误名单含 storm-fuse Purpose 句；主 spec.md:5 原句“长上下文同形态挂审”属实） |

## 已核对无问题

- T1 断言不需调整：02.201 后每次折叠只剩会话级切面（判定成立一次、产物 `facts.go:179` 一次，`requestSessionCheckpoint` 按会话去重 checkpoint.go:699-713），加测试内显式 `CheckpointSession`（:123）与关闭收尾（invoke.go:161），checkpoint 批数 ≥ 4；每个批封段后 `archiveCandidatesAt` 搬走除最新外全部，热卷恒为 1 封段 + 开段、归档 ≥ 1 段，与 02.200/02.204 文字及 log-archival delta:67-70 一致。
- delta 标题 27 条：工作区主 spec 全部逐字对应（MODIFIED/REMOVED 存在、ADDED 不存在）；仅 HEAD 比对差 4 条 → frontier 3。无 `RENAMED` 段。
- (c) 无叶的 `-run` 命名他叶删除的测试：01.101 删三测、02.201 删一测、02.203 删四测、01.103 删 `long_context_fuse_test.go`（仅 `TestLongContextFuse`），各叶 `-run` 均不含。
- (b) 其余 α 测试：既有者均以 `^func` 命中（`TestSessionCheckpointNamesTheChainWithoutEnteringIt`:1797、`TestFoldCriterionJudgesTheConversationNotTheReceipts` facts_test.go:661、`TestFoldWindowSemanticsUnchanged` request_test.go:943、`TestOrdinaryIndexedKeyDoesNotSealSegment`:81、`TestSealFailureKeepsCommittedValuePublished`:582、`TestCutCommitMaintainsLiveJournal`:105 等）；新建者所在叶行以 α 列名。
- (d) claims C1–C11 各指向在 α⁺/α⁻ 列出同名锚的叶（C1/C8→02.203/02.204，C2→02.201，C3/C4/C5/C6→01.101，C7→03.301，C9→02.202，C10→01.102，C11→01.103）。
- 01.101 的 `HotLogMaxBytes`/`ArchiveMaxAge` 测试引用面（11 文件）全在其列举或泛化写面内；ledger 非测试消费者仅 config.go:280 传参（可暂传零值，签名改动归 02.203）。
- 02.203 与 01.103 无测试文件相交（assembly 测试引用长上下文符号者为零）；01.102 的 assembly 测试写面仅 request_test.go。
- `scripts/gates/lint.sh:142-143,107-108,124-125,130-131,154,164` 实际调用 03.301/03.302 的检查器，αᶜ 成立；`check_plugin_mounting.py` 与 `plugin_mounts.json` 存在。
- `go build ./...` 与六包 `go vet` 在 HEAD 均 exit 0；症状锚文件可编译。
