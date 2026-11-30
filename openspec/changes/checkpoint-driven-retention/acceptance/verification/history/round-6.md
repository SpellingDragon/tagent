verifier: 独立只读审者（general-purpose 子代理，round-6，≠实施者，无对话历史）
scope: 审 round-5 七项闭合；新扫 01.104（事实落链次序、插件目录形态、锁与生命周期）与 02.201 依赖重排后的图一致性
inputs: openspec/changes/checkpoint-driven-retention/**（39 文件，未入库，以当前工作区行号为准）；assembly/{host_reload,facts,request,run,age_fold,plugin_catalog,compress_consumer,commit}.go；api/event/config_change.go；api/plugin/{material,phases}.go；runtime/agent/loop.go；features/rl/lease_observer.go；golden/runtime/{plugin_mounts,architecture,window_bounds}.json；scripts/gates/check_plugin_mounting.py；assembly/facts_test.go
not-given: 对话历史与实施代码；未运行任何测试、python 门禁、openspec validate；未读 symptom_anchor_test.go（不在我两项重点内）
commands:
- find openspec/changes/checkpoint-driven-retention -type f → exit 0
- git grep -n -E 'ConfigChangeFor|MetaKeyConfigChangeGeneration|TypeConfigChange' -- '*.go' → exit 0
- git grep -n -E 'current[[:space:]]*=[^=]' -- 'assembly/*.go' → exit 0
- git grep -n -E '\.After\(ctx' -- '*.go' → exit 0
- git grep -n -E '\.AttachReplay\(' -- '*.go'（排除测试）→ exit 1（生产零调用）
- git grep -n -E 'commitFactFor|afterPass|factPipeline|pipeline\.After|CommitToSession' -- assembly/host_reload.go → exit 1（零命中）
- git grep -c -E 预算符号 -- assembly/facts_test.go 等 02.202 五文件 → exit 1（零命中）
- git grep -n -E 'replay_window|summary_budget_bytes|long_context_tokens|LongContextTokens' -- golden/runtime/window_bounds.json → exit 0（7 行）
- git grep -n -E '^func (TestFoldJudgmentRequestsSessionCheckpoint|TestRestartColdStartRecomputesTheWindow)\(' → exit 0（仅后者命中）
- git grep -n -E '\.ObserveCommit\(|func candidateInService' -A6 -- assembly/host_reload.go → exit 128（-A 位置错误，改用 sed -n 重读）
- grep -rn / sed -n / cut（计划目录与源码行）→ exit 0
- go build ./... → exit 0
- go vet ./assembly ./api/event ./runtime/agent ./features/rl → exit 0
frontier: 7 项未闭合
1. [高] 01.104 的生产触发路径不存在：binding 维度 config_change 事实经 h.run.commitFactChecked 落链，该入口只折叠 state seam、不跑任何 pipeline After pass；After pass 只由 Loop.commitFactKey（model 维度走此路）、CommitToSession、tools.go:129、consumer.go:1373 驱动。计划中的 PostCommit 观察者对 binding 事实永不触发，αᶜ TestContextWindowHotChangeAppliesToLiveSession 在 01.104 写面（无 host_reload.go）内无法转绿；计划全文未提落链入口 — evidence: assembly/host_reload.go:316-317；assembly/facts.go:98-183；runtime/agent/loop.go:738-760；assembly/run.go:3937；01 tasks.md:6；01 design.md:15 — fix: 01.104 写面补 assembly/host_reload.go:317，落链改走 h.run.loop.CommitFactFor(ctx, event.AgentID(change.Agent), fact.Event(...))（先例 run.go:3937），锁表加 host_reload.go 行（01.104 持有，01.103、02.201 等待）或 01.103 前置补 01.104。
2. [中] 派发契约自相矛盾：锁表释放列三处仍写"01.101 验证 exit 0 后当场派 02.201"，与 ORCH:18 前置集（01.102、01.103、01.104、02.202）相抵；ORCHESTRATION.md 是唯一派发依据，按锁表派发会让 02.201 与 W1 三叶同写 request.go、host_reload.go、age_fold.go、facts.go、plugin_catalog.go、facts_test.go — evidence: ORCH:44、48、49 对 ORCH:18 — fix: 三格改为"四前置验证后派 02.201"。
3. [低] 前置/锚残留：(a) 02 tasks.md:4 残留 grep 要求 commitFactChecked 零命中，但合并后函数的存活名未定；(b) tasks.md:52 的 02.203 前置只列 01.101（ORCH:20、design.md:34、mermaid B1→B3 均为 01.101+02.201）；(c) 03.303 前置四处不一：ORCH:24 含 01.104、02.201，tasks.md:56 缺二者，mermaid 缺 B1→G3，design.md:38 只有 02.202、02.203、03.302 — fix: 三处对齐 ORCH，02.201 行写明合并后函数名。
4. [低] 观察者侧无 ConfigChange 结构可读：event.Event 只在 Meta[MetaKeyConfigChangeDimension] 与 Owner.AgentID 携带该事实；01 tasks.md:6 写"ConfigChange.AgentID 与 Dimension"会误导访问器选择 — evidence: api/event/config_change.go:179-206；features/rl/lease_observer.go:107-113 — fix: 叶行改为 evt.Owner.AgentID 与 evt.Meta[event.MetaKeyConfigChangeDimension]。
5. [低] "scoped 与 seam 两类地址"对 seam 不可实现：bare-session 注册键无 agent，agentOfSessionLocked 对它返回空；且生产零调用 AttachReplay seam — evidence: assembly/compress_consumer.go:629-644；01 tasks.md:6；01 closure.tsv:5 — fix: 刷新范围限定 addr.AgentID == agent 的 scoped 键，seam 窗口归调用方。
6. [低] 01.104 锚表：closure.tsv:5 的 e2e_anchor 与 failure_anchor 同为 TestRestartColdStartRecomputesTheWindow，该测试 HEAD 已存在（用 ReplayWindow 字段，由 01.101 迁移），01.104 前后皆绿，不能作失败锚，叶行也未标"既有"；02.202 两锚（02 tasks.md:5）与 02.203 两锚（:6）HEAD 无 ^func，仍未标"新增" — evidence: assembly/facts_test.go:1197、1209 — fix: failure_anchor 改 TestContextWindowHotChangeAppliesToLiveSession，重启锚标既有、四新锚标新增。
7. [低] 03.302 的 α⁻ grep 覆盖 golden，window_bounds.json 现有 7 行命中（:7、16、61、70、73、103、130）只有 03.301 清除；03.302 前置无 03.301，tasks.md:58 称二者可并发 — fix: 03.302 验证前置补 03.301（写面仍可并发，grep 在含 03.301 的候选上跑）。另：启动门（ORCH:31）已具"先提交"次序，但缺"未提交不得派发"与核对命令，tasks.md:4 启动门未引用它，D1（design.md:5）与 F1（tasks.md:62 的 ab894c51..HEAD）仍以 ab894c51 为基线——该提交落地后应改基线，否则 F1 会把前置转正的「远端声明必显式 context_window」计成计划外漂移。
verdict: 有保留

## round-5 七项闭合核对

| # | 结论 | 证据 file:line |
|---|---|---|
| 1 | 部分闭合 | 前置集已改正：ORCH:18、tasks.md:50、design.md:32、mermaid tasks.md:14-17、02 proposal.md:7；tasks.md:58 并发声明已重写、tasks.md:51 括注已改。残留：锁表释放列 ORCH:44、48、49（→ frontier 2）；02 tasks.md:4 grep（→ frontier 3a） |
| 2 | 闭合 | ORCH:21、tasks.md:53、design.md:35、mermaid B1→B4（tasks.md:19）、02 proposal.md:7 |
| 3 | 部分闭合 | ORCH:31 已写成“派发启动门：先单独提交…使 HEAD 成为计划所称基线”并列四标题与“提交需用户明示”；缺禁止句与核对命令，tasks.md:4 未引用，D1/F1 基线未跟（→ frontier 7 末句） |
| 4 | 部分闭合 | ORCH:5“11 个实施叶”、01 tasks.md:3 措辞、ORCH:24 含 01.104 已改；tasks.md:56 与 design.md:38 未跟（→ frontier 3c） |
| 5 | 部分闭合 | tasks.md:52 已“八个”；前置栏仍只列 01.101（→ frontier 3b） |
| 6 | 部分闭合 | 02 tasks.md:7 `-run` 已补 α⁻ 名；03 tasks.md:3 grep 已补 `SummaryBudgetBytes|AgeSummaryTextLimit`；02.201 三锚已标“新增”（02 tasks.md:4）；02.202/02.203 四锚未标，01.104 既有锚未标（→ frontier 6） |
| 7 | 闭合 | hot-log-bounds delta:28-29 改为“一个封段加开段的状态下迎来又一条 checkpoint 批”并附不变量；log-archival delta:45、51-52 改为“第二个批”；03 tasks.md:5 CHANGELOG 补 `threshold`/`prompt_tokens` |

## 已核对无问题

- B1 次序：发布先于落链——host_reload.go:292 调 publishDeclared，run.go:863-866 在 `r.mu` 下同步写 `r.current = cand.Plan`，事实到 :316-317 才落链；观察者经 `r.current.Plan.Declaration` 读到的已是新声明，无须按 `MetaKeyConfigChangeGeneration` 查账本（若更新一代发布已落地，按代反查会取到更旧声明）。`PublishUnchanged` 不落事实（:314）。
- `agentOf(evt)` 与 `ConfigChange.AgentID` 相等：facts.go:889-896 Owner 优先，`ConfigChange.Event` 把 AgentID 写入 Owner（config_change.go:204）。
- B2 目录形态可表达：run 级先例 `final-round`（plugin_catalog.go:115-122）与 `compress-consumer`（compress_mount.go:22-34，run 级 PostCommit 观察者，Material 见 compress_consumer.go:152-165）；`PortFactObservation` 允许 `RecordGap`（api/plugin/material.go:181）；`checkPluginCatalog` 只查重名（:212-226）；run 级实例进入每个 agent 管道（:404），`plugins:` 声明点名 run 级插件被拒（:315-319）。
- `check_plugin_mounting.py` 免检文件为 `assembly/compress_mount.go`、`assembly/plugin_catalog.go`（architecture.json:63-66）；`mountBuiltinPlugins` 只展开调用结果（:358-367），门禁读作已解析集合（脚本 ：22-24）；`plugin_mounts.json` 无需登记，golden 与 scripts 中无内置插件名清单。
- B3 锁纪律：观察者自行取 `r.mu`（age_fold.go:225-228、241-243），派发时不持 `r.mu`；`attachDeclaredReplay` 不跨 attach 持锁，对已持有注册只读不换（facts.go:724-736），重发布不替换条目。
- B3 刷新与 attach 竞争为良性：attach 发生在提交的 landing 临界区内（facts.go:127-182，attach 在 ：175），触发刷新的 config_change 提交须先取得同一 `r.landing`，故刷新要么先于 attach 对 `r.current` 的读取（attach 即取新声明），要么后于 attach（覆写整条 entry，request.go:536）。重投同一事实时发布已落地，attach 仍读新声明。前提：刷新只经该事实的 After pass 触发（即 frontier 1 的修法）。
- `foldWindowOf` 已含 `normalizeFoldWindow`（request.go:612-619），刷新写入的窗口形态与 attach 一致；折叠判定读 `held.window` 按值取快照（age_fold.go:240-248），满足「压缩参数同代快照」。
- B4 依赖图：02.201 前置在 ORCH:18、tasks.md:50、design.md:32、mermaid、02 proposal.md:7 五处一致；W1 三叶写面两两不相交（02.202 五文件零预算符号；01.104 两个新文件加 facts.go、plugin_catalog.go）；02.204 前置 {02.203、02.201、01.102} 使 T1（封段随批、预算门已删、夹具键）与 T3（节奏与 run 级触发已删）均可绿，与 design.md:35 的理由一致。
- 02.202 请求点 age_fold.go:199 之后、`FileCompressRequest` 之前的行号与 HEAD 相符（:188 廉价门、:199 判定、:202-206 提交）。
- `go build ./...` 与四包 `go vet` 在 HEAD 均 exit 0。
