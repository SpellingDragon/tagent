verifier: 独立只读审者（general-purpose 子代理，round-4，≠实施者，无对话历史）
scope: 审 checkpoint-driven-retention 规划对 ab894c51 的 round-3 九项闭合，与 round-3 之后新增面的七项（CheckpointAfterFold 删除、01.103、01.101 gist 级联、01.102 伴生、02.203/02.201 测试处置、验证命令可绿性）
inputs: openspec/changes/checkpoint-driven-retention/**（39 文件，未入库，以当前工作区行号为准）；assembly/{checkpoint,run,facts,compress_consumer,invoke,task_checkpoint,summary_gist,request}.go、checkpoint_test.go、compress_checkpoint_test.go、anchored_boot_parity_test.go；runtime/agent/{fuse,loop,request_assembly}.go；runtime/state/durable.go；memory/replay/age_segments.go、age_segments_test.go、age_plan.go；memory/ledger/segment_store.go；api/config；openspec/specs/storm-fuse/spec.md；tests/integration/execution/{response_call_cap_fuse,storm_propagation_fuse,long_context_fuse}_test.go
not-given: 对话历史、实施代码；症状锚、python 门禁与任何测试均未运行
commands:
- `git rev-parse --short HEAD && git branch --show-current` → exit 0
- `git status --short`（仅看工作区形态，未改任何文件）→ exit 0
- `go build ./...` → exit 0
- `go vet ./runtime/agent ./api/config ./memory/replay` → exit 0
- `git grep -n -w -E …`（只读；计划目录未入库故 git grep 不及，改用 grep）→ exit 0
- `grep -n` / `sed -n` / `wc -l`（只读，取源码行与计划行）→ exit 0
frontier: 7 项未闭合
1. [高] 01.103 触碰集漏 `batchDoc.Threshold/PromptTokens`（json `threshold`/`prompt_tokens`）与 reason 文案：二者直接取自 `ruling.threshold/tokens`，任务删 ruling 字段并要求 `approxPromptTokens` 零命中，则 `batchDoc` 必失 `prompt_tokens`；而保留测试 `tests/integration/execution/response_call_cap_fuse_test.go:412`（`TestResponseCallCapFuse`，正是 01.103 的 αᶜ）与 `storm_propagation_fuse_test.go:260` 断言审批摘要头含 `"prompt_tokens"`（:37 注释同钉），两文件不在写面 — evidence: runtime/agent/fuse.go:258-259,295-296,307；01 tasks.md:5 — fix: 点名 `batchDoc` 两字段与 reason 改写，两测试文件入写面并删 `"prompt_tokens"` 期望，03.303 CHANGELOG 记审批文档字节形态变更（digest 覆盖该字节）。
2. [中] 01.101 把 `TestSymptomAnchorCompressionStaysBounded` 改写为"摘要行 ≤ `mappedSummaryRunes`"不可断言：该测试在 `memory/replay` 包，只见原始投影条目；120 rune 截断只在 `assembly/facts.go:1004`（映射摘要），replay 的 `historySummaryLine`→`foldLineOf` 原样拼 `entry.Summary`，无上界，且 assembly 常量对 replay 测试不可见（反向依赖）。另 `TestBandSummaryPromptStatesTheDeclaredBudget`（:486，`bandSummaryInstruction(512)`）与 `TestTinySummaryBudgetIncludesPresentationOverhead`（:584，`summaryTextRoomOf`）钉的正是被删语义，无处置；01.101 `-run` 不含任一 gist/压缩锚 — evidence: memory/replay/age_segments.go:637-642,689-690；memory/replay/age_segments_test.go:1280-1303；assembly/summary_gist_test.go:486,584；01 tasks.md:3 — fix: 锚改为"折叠后 history summary 恰一条、其行数 ≤ 被吃条目数、再折叠只出一条按键引用行；渲染体积 ≤ 条目数×行上界（夹具行长）"，两测试写入删除/改写处置，`-run` 增 `TestSymptomAnchorCompression|TestCompressionSummary|TestBandSummary`。
3. [中] 规格与设计对"折叠后崩溃恢复"的机理陈述与代码不符：delta 场景写"由最近一条 run 级 checkpoint 的切片加其 quiet 标记之后的全部尾段键恢复"，D7 与 02 design 写"尾段从上次进程关闭起算"。实际 `newestCheckpointRef` 只按冻结类型取最新（不分会话级），会话切面更新时它被当作框架切面恢复，`SeatRestore` 拿不到 tasks 切片 → `Seat` 走 `len(stated)==0` 分支整日志加载，run 级切片与 quiet 尾界根本不被读。删 `CheckpointAfterFold` 后这是每次"折叠后崩溃"的必经路径。正确性无损（整链回放），代价陈述失实 — evidence: assembly/checkpoint.go:837-842,1086-1121；runtime/state/durable.go:440-446；02 specs/session-checkpoint-material/spec.md:25；design.md:87；02 design.md:7 — fix: 场景改写为结果句（任务键全部在场），D7/02 design 改记"会话切面为最新时任务账户整日志加载"。
4. [低] round-3 #8 未动：`01 acceptance/closure.tsv:3` 仍以 `TestBudgetReservesOutputAllowance`（request_test.go:895，经 `AccountRequestBudget` :627 取 total，随 01.102 必红）作 failure_anchor 且无处置；:4 e2e 与 failure 同为 `TestResponseCallCapFuse`，与 01 tasks.md:5 的 α⁻ 不一致 — fix: :3 换/删锚并入 01.102 处置，:4 failure 改 `TestRemovedBudgetKeysAreUnknown` 扩例。
5. [低] 措辞残留：`ORCHESTRATION.md:55` 仍写"存量会话才按新窗口折叠"，与 01 design.md:15、spec.md:5、tasks.md:3"已登记会话不刷新"相反；`ORCHESTRATION.md:20` 02.204 前置缺 01.102（02 tasks.md:7、design.md:34 已补）；锁表 :45 `compress_consumer.go` 等待表缺 02.201（02.201 删其 :621）；一级 tasks.md:13、design.md:39、02 proposal.md:20-21 仍把摘要预算传递归 02.202、OpenTier 门收口归 02.203；design.md:33、tasks.md:45 仍写"七个"探针测试 — fix: 对齐。
6. [低] 02.201 测试迁移漏点名：`TestCheckpointFollowsTheFoldThatDropsMaterial`（checkpoint_test.go:1098，:1101-1102 设节奏、:1125-1129 等 run 级切面越过产物 seq）钉的正是 `CheckpointAfterFold`，应整测删除而非"改写"；:6358 在 `TestQuietPointUnreachableToleratesOverBudget` 内读 `checkpointDuePending`，须在 02.201 先改到可编译，02.203 才删该测 — evidence: 02 tasks.md:4 — fix: 两处写入处置。
7. [低] 03 design.md:33 说 `storm-fuse` Purpose 句"长上下文同形态挂审"（主 spec.md:5）走勘误，但 03 tasks.md:5 与 03 design.md:42-43 的勘误名单未列；03 design.md:14 仍写"相对上一提交只减不增"，与 03 tasks.md:3"基线存于 JSON"不一致 — fix: 补入勘误名单、改 :14。
verdict: 有保留

## round-3 九项闭合核对

| # | 结论 | 证据 file:line |
|---|---|---|
| 1 | 部分闭合 | 01 tasks.md:3（`summary_gist.go`、`summary_gist_test.go`、`age_segments_test.go` 入写面，三锚点名）；改写不可断言、`-run` 未含、两枚预算钉测无处置 → frontier 2 |
| 2 | 闭合 | 02 tasks.md:4（两测试文件入写面、节奏驱动测试改显式驱动）；ORCHESTRATION.md:17,46（锁持有者改 02.201→02.203） |
| 3 | 闭合 | 01 design.md:15；01 specs/config-hot-reload/spec.md:5,68-69；01 tasks.md:3；ORCH:55 残留 → frontier 5 |
| 4 | 闭合 | 01 tasks.md:4；`git grep -w` 复核：`AccountRequestBudget`/`textTokens`/`knownBudgetFace`/`BudgetFace*`/`.Sources`/`.source` 非测试消费者仅在 request_assembly.go、loop.go、request.go |
| 5 | 部分闭合 | 02 tasks.md:7、design.md:34、tasks.md:46 已补 01.102；ORCHESTRATION.md:20 仍只列 02.203 |
| 6 | 闭合 | 02 tasks.md:6（八测试、三条改写、`-run` 含第八）；design.md:33、tasks.md:45"七个"残留 |
| 7 | 部分闭合 | proposal.md:34、design.md:75 已改；tasks.md:13、design.md:39、02 proposal.md:20-21 仍陈旧 |
| 8 | 未闭合 | 01 acceptance/closure.tsv:3,4 与 round-3 时相同 |
| 9 | 部分闭合 | 03 tasks.md:3（基线存 JSON、checker 文案入残留 grep）；03 design.md:14 未改 |

## 已核对无问题

- 02.201 (a) 成立：quiet 标记唯一写点为 `checkpointLocked`→`stateQuietPoint`（checkpoint.go:394,446-460），会话级 `checkpointSessionLocked`（:490-524）不写；`tailFactKeys` 以最新 quiet 标记为界、无标记返回 nil=整日志（:1086-1121），删折叠时 run 级切面不丢任务键。
- 02.201 (b) 成立：`requestCheckpoint` 调用方仅 `noteCheckpointCommit`（:605,611）与 `CheckpointAfterFold`（:811）；`checkpointDue` 通道仍由 `requestSessionCheckpoint`（:699-713）与 filer（:661-672 `takeSessionDue`）使用，须保留；`fileClosingCheckpoint` 由 `invoke.go:161` 调用，`CheckpointFiled` 虽无非测试消费者，但 `restoreCheckpoint`（:881）仍写、二十余测试读，保留正确。级联须同时删 `checkpointLocked` :413-414 的 `checkpointCommits/checkpointAt` 重置与 `checkpointDefaults`（:291-303）。
- 02.201 (c) 成立且非新路径：无 run 级切面时 `restoreCheckpointState`→`restoreNewestCheckpoint`→`held=false`→`RestoreEmptyState`（run.go:1125-1132），各持有者空态+整链回放；有会话切面更新时按 frontier 3 整日志。`judgeContributedSliceCoverage` 对七个框架切片一律跳过（checkpoint.go:108-116,935），不会误置 `fullReplayOnBoot`；HEAD 上折叠产物一次唤醒内会话级后落（filer 先 run 级后会话级），"会话切面为类型最新"的启动路径已在现存行为中。
- `TestCheckpointEmittedAtCadenceAndFold`（:44）可改写：其"折叠"半段实为"静息链上显式 `Checkpoint()`"（:104-115），无折叠依赖；`TestCheckpointCadenceNeverTakesAHoldersLock`（:821）可以折叠产物的会话请求复现同性质。
- 01.102 `RequestBoundary.ProjectionBudget` 删除与"装配上限保留"不矛盾：字段只是预算裁决循环的 override 通道（loop.go:1009-1056→request.go:1127→`projectionBudget(…, override)` :1196），普通请求 override=0 时上限仍取 `window.MaxTokens`（=`context_window`）。
- 01.103：`LongContextTokens`/`fuseRuleLongContext`/`messageOverheadBytes` 非测试消费者全部在写面（api/config :144,:164,:239；host.go:804-807；host_reload.go:729；fuse.go；request_assembly.go:381；loop.go:1049,1769-1772）；无 yaml 声明；`SetDefaultFuseLimits`/`FuseLimits{LongContextTokens}` 仅 long_context_fuse_test.go 与 request_assembly_test.go 构造；`callRuling.tokens` 删后无其他读者。
- `storm-fuse` delta 标题「长上下文防线同挂人审」「关闭态零行为差异」与主 spec.md:29,37 逐字一致。
- 01.101 gist 级联：`historySummaryOf` 的预算分支仅 `age_plan.go:98,124`、`age_segments.go:487,517` 读；`mappedSummaryRunes` 读者 facts.go:1004、host_delivery.go:2326 不受影响；`compress_checkpoint_test.go:713`、`tests/integration/host/summary_budget_test.go:61` 落在泛化测试写面内。
- 02.203 八测试"删四改四"与源码相符：`TestRecoveryEntriesPreserveStateAndObligations` 只在 :5995 设 `HotLogMaxBytes`；`TestSegmentRotationSealsAfterACutCommit` :6106 `!= 2`、:6112 另开 `ArchiveRoot` 的改写可行；`TestHotLogPlateaus…` 的无归档对照（:7151-7184）以 T1 症状为预期，删除正确。
- 01.102 残留 grep `-- 'assembly/*.go' 'runtime/agent/*.go'` 在 HEAD 唯一 `.WithBudget(` 命中为 request.go:842，`host_capture.go` 不在其中，零命中可达。
- `go build ./...` 与 `go vet`（三包）在 HEAD 均 exit 0；工作区另有未提交的 `config-surface-normalization` 删除，与本计划无关。
