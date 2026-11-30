# 设计：checkpoint-driven-retention

## D1 权威、证据与基线

权威顺序：用户已确认的行为目标 → `ab894c51` 源码 → 已归档规格 → 旧台账。旧注释、已勾选、门禁绿与历史审报告都不自证正确。

证据分级：源码实证（本文行号按 `ab894c51`）；待实施期核实；推断。前置差异快照在 [acceptance/baseline/](acceptance/baseline/)，F1 以该快照为对照，不用 HEAD 追认工作树既有转正。

## D2 域与边界

| 域 | 目录 | 触碰面 | 职责 | 禁止 |
|---|---|---|---|---|
| 01 配置、折叠与绑定 | `changes/01-config-surface/` | `api/config/*`；`assembly/{host_document,host_reload,host,run,request,age_fold,plugin_catalog,plugin_catalog_test,compress_consumer,summary_gist,facts,replay_window,skeleton_assert,checkpoint}.go`；`runtime/agent/{loop,request_assembly,fuse}.go`；`memory/replay/*`；`memory/ledger/{config,atomic_store}.go`；`scripts/gates/check_event_integrity_mutations.py`（P0 目录计数与 P8 删除）；已预置锚所在测试文件；example yaml | 删五个键；折叠分母改 `context_window`；binding 事件即时刷新存量窗口；删预算门与长上下文熔断；归档根单一 helper 落在引擎开点 | 不改 checkpoint 事实格式；不动 ledger 封段/搬迁 |
| 02 checkpoint 与热窗 | `changes/02-checkpoint-retention/` | `assembly/{checkpoint,run,facts,age_fold,compress_consumer,summary_gist,host_delivery,host_delivery_checkpoint,checkpoint_inputs,compress_checkpoint,skeleton_assert,request}.go`；`runtime/state/checkpoint.go`；`runtime/agent/{loop,request_assembly,skeleton_assert}.go`（notice 读路径与 `RequestChain`）；`memory/ledger/{journal_kv,journal_segment,config,archive}.go`；相关测试与 contract 示例 | 删节奏与 run 级折叠切面；framework/session 恢复所有权分离；完整地址折叠链（含 notice 读面）；同代快照；checkpoint 批封段；搬走除最新外全部 | 不改事实身份与跨档读取三态；除 session slice payload 新增 agent 外不改 checkpoint 外层 JSON 键 |
| 03 门禁、规格与文档 | `changes/03-gates-and-specs/` | `scripts/gates/*`（含 `lint.sh`、runtime workflow/plan 自测、事件变异 P1–P7 的 evidence_ref）、`golden/runtime/*`、`openspec/specs/**`、`openspec/changes/checkpoint-driven-retention/specs/**`、`docs/**` | 冻结 allowlist；删过程门及全部消费者；规格 delta；文档同步 | 不改产品代码；不改冻结归档 |

三方印证：域 proposal 的依赖节、一级 [tasks.md](tasks.md) 图与清单、叶正文的实际前置。

## D3 波次与依赖

| 叶 | 前置 | 波次 |
|---|---|---|
| 02.200 T1/T3 症状锚重红 | 无 | W0 |
| 01.101 配置面删五键与默认派生 | 02.200 重红 | W1 |
| 01.102 删除请求预算门 | 01.101 | W2 |
| 01.104 binding 事件即时刷新存量窗口 | 01.101、01.102（αᶜ 依赖预算门删除） | W2 |
| 01.103 删除长上下文熔断机制与 `FuseLimits` 字段 | 01.102；次序在 01.104 之后 | W2 |
| 02.202 完整地址折叠链与判定时快照 | 01.101、01.103（01.104 传递） | W2 |
| 02.201 删节奏、run 级折叠触发并分离恢复所有权 | 01.102、01.103、01.104、02.202 | W2 |
| 02.203 checkpoint 批封段、维护完成与归档候选 | 01.101、02.201 | W3 |
| 02.204 T1/T3/T5 转绿 | 02.203、02.201、01.102 | W3 |
| 03.301 allowlist 冻结门 | 01.101、01.102、01.103、02.201 | W4 |
| 03.302 删过程门、全部消费者与 golden 适配 | 01.101、01.102、01.103、01.104、02.201、02.203；验证前置 03.301 | W4 |
| 03.303 规格与文档 | 01.102、01.103、01.104、02.201、02.202、02.203、03.302 | W4 |

W0 重红未完成前不派 01.101。W1 只含 01.101。W2 串行：01.102 → 01.104 → 01.103 → 02.202 → 02.201——01.104 的 αᶜ 依赖 01.102 的预算门删除（否则热更后的回合被 `ErrRequestBudgetExceeded` 拒发）；02.202 触碰 `runtime/agent/loop.go` 的 notice 读路径，经 01.103 前置与 `runtime/agent` 共享写面串行，不与 01.102/01.103 并发；02.201 因提交函数合并等待全部前置。

## D4 合并规则与不提交基线

- 一级 delta 由 `openspec archive` 同步；域级 delta 人工原字节搬运，禁 `## ADDED/MODIFIED` 直写主 spec。
- 产品合同只留域 spec；一级 `orchestration` 只约束派发、依赖、合并与放行，不重复产品立法。
- REMOVED 只指向已归档变更转正后的主 spec；冻结归档与历史审报告不改写，现行主 spec 经 MODIFIED/REMOVED delta 修改。
- 本轮不提交：代码 diff 以 `ab894c51` 为基线；四主规格与 `doc_budget.json` 以 [acceptance/baseline/](acceptance/baseline/) 为基线。F1 同时报告两组 diff，禁止把前置转正计成本次漂移。
- `window_bounds.json` 键集只减不增；`doc_budget.json` 的生效 `baseline` 测量字段按候选树实测更新，`raises` 同批记录 `authority=用户授权`；未授权则 ◉ 停点。
- F 勾选先于 archive；归档目录冻结。

## D5 三级验收

| 级 | 判据 |
|---|---|
| 叶 | 三锚非空转：正锚点名测试与 `-run` 逐字符；负锚具名错误；消费者锚经生产入口 |
| 域 | 域内叶全绿；`closure.tsv` 每条产品叶有生产入口与可达锚 |
| 变更 | T1–T9 红→绿；五个键、两个节奏常量及被删机制零残留；冻结门负例被拦；全量门禁 exit 0；独立审末轮 frontier 空且 verdict 放行 |

| 症状 | 承载叶 | 绿判据 |
|---|---|---|
| T1 默认部署热卷有界 | 02.200 → 02.203/02.204 | 先从持久索引加 body 证明自动会话 checkpoint 的 owner；判据为切面覆盖而非逐 fold 唯一 key——每个 fold 记录其 product 事实的 partition/seq，要求存在 owner 正确的 session checkpoint 且其 cut offset ≥ 每个 fold 的 product 位置；同一 filer 唤醒内多个 fold 可共享一条 cut（按地址合并请求是既有语义），累计计数不足以证明。再证明关闭前无 run 级切面、两次折叠后热卷 = 1 封段 + 开段；旧段在 `<path>.archive`；最早事实按身份可读；不手工补 checkpoint |
| T2 单容量旋钮 | 01.101、01.102、02.202 | 只声明 `context_window` 即挂载 age fold；到 `0.8 × context_window` 折叠；固定提示与通过装配上限的投影整包发送，不因总估算 token 拒发 |
| T3 不折叠不切 | 02.200 → 02.201 | 不折叠、进程未关闭的会话 35s 内无新 checkpoint |
| T4 旧键拒绝 | 01.101 | `replay_window:`/`long_context_tokens:` → `ErrUnknownConfigKey`；`archive_root` 经 `Abs`/`Clean` 后等于 path → `ErrArchiveConfig`；memory 无 `context_window` → `ErrMemoryDeclaration` |
| T5 存量根 bootstrap | 02.204 | 首次 checkpoint 整段封存，再次 checkpoint 后搬走；热卷有界 |
| T6 CI 拦概念债 | 03.301 | 新增登记项缺 `raises`/反事实即红；新增未登记数值字段即红 |
| T7 多会话崩溃恢复 | 02.201 | framework lookup 只接受空 session；A 的会话 cut 不截断 B；无 framework cut 时全量索引回放，两会话事实均恢复 |
| T8 同 session 多 agent 热更/折叠 | 01.104、02.202 | projection、窗口、compress source/product、gist、consumer pending、session state snapshot、checkpoint owner/slice 与 notice 读面（`NoticeBoundary`/`NoticesFrom` 经携带完整地址的 `RequestChain`）均按完整 `event.Address` 确权；各 agent 走自己的折叠链，B 的 notice 边界与 notice 事实不读 A 投影；非正常关闭后同 session 两 agent 两 partition 各恢复自己的最新会话切面；存储仍按 partition+session 隔离 |
| T9 热更落在判定与执行间同代 | 02.202 | live request 携带判定时 `FoldWindow` 快照；热更换窗后执行仍用该快照；恢复时无快照的旧 judgment 按当前声明重判或跳过 |

## D6 删除与保留

删除：`replay_window`、`summary_budget_bytes`、`hot_log_max_bytes`、`archive_max_age`、`long_context_tokens` 五键（01.101）；`CheckpointCommitInterval`、`CheckpointPeriod`；`CheckpointAfterFold`/`requestCheckpoint`/run 级 due；`commitFactNoCadence`；请求预算门；长上下文熔断机制与 `FuseLimits.LongContextTokens`（01.103）；字节/年龄归档筛选；`check_dod_coverage`、CI `archive-preflight` 及其全部消费者。

保留：`context_window`、`compress_threshold`(0.8)、`keep_recent_tasks`、`max_tokens`、`final_round`、`archive_root`（缺省 `<path>.archive`）、三挂点/死生产者/race/严格解码门。不新增维护延迟配置旋钮。

## D7 关键设计取舍

- **一个容量旋钮**：`context_window` 同时是折叠分母与装配上限；固定提示、工具声明在其外，由部署者保证总请求不超过模型窗口。不再有客户端预算裁决。
- **绑定事件消费**：发布先于 `config_change(binding)` 落链；事实改走 `loop.CommitFactFor` 以跑 After pass；run 级插件 `replay-window` 只即时刷新 scoped `replayEntry.window`，projection 不动。
- **会话级生产自动 checkpoint**：折叠判定成立与折叠产物落链只请求会话级切面；进程关闭才落 run 级收尾切面。显式 `Run.CheckpointSession` 与 `Run.Checkpoint` 均为管理 API，不是生产自动触发路径，均不得用于证明自动接线。
- **恢复所有权分离** [C14]：framework lookup 显式要求空 session；只有 framework cut 可写全局 `checkpointOffset/checkpointSlices`。会话 cut 只恢复该 partition+session 的切片，绝不设置全局 offset；无 framework cut 时全量索引回放，不能拿会话 cut 当全局上界。
- **完整地址折叠链** [C15]：fact→fold/checkpoint 在进程内按完整 `event.Address` 确权。`compressSessionSource`、product store、`summaryGists`、consumer pending、`StateRegistry.SnapshotSessionState`、四个 session slice 与 notice 读面（`noticeProjection.NoticeBoundary`/`NoticesFrom` 经携带完整地址的 `RequestChain` 解析 scoped 投影，`loop.go` 以 `inv.Address` 构造）均收完整地址；checkpoint owner/partition 取 `addr.AgentID`，不再用 `agentOfSessionLocked` 推断；`restoreSessionCheckpoints` 按 partition+session 去重与确定排序，同 session 跨 partition 切面互不覆盖。compress checkpoint wire 按地址保存并新增 `agent`，旧 payload 缺 `agent` 时只从持久证据归属：会话切面读 checkpoint owner，framework 切面读同块 projection 的 session→agent 映射；不唯一或 session 不一致则以 `ErrCheckpointUnreadable` 拒 boot（含旧 framework 切面关闭时仍留未执行 judgment 且 session 被 ≥2 agent 共享的情形：具名拒 boot、保留数据、隔离该 checkpoint 后全量重放，不猜 agent）。生产存储链仍以 partition+session 隔离，checkpoint 键、事实身份与链格式不变。
- **判定时快照** [C13]：live compress request 携带判定时的 `FoldWindow` 快照进入 consumer pending，执行只用该快照，多条 judgment 的 plan 按各自所携快照逐条计算。恢复时无快照的旧 judgment 按当前声明重判或跳过，不得拿新窗口执行旧判定。
- **热窗恒一封段**：每个成功返回的 checkpoint 批封段后，搬走除最新封段外全部；无字节、年龄或代数旋钮。
- **维护完成才报成功** [C16]：active walk 使维护 pending 时，checkpoint 批返回 `ErrCommitUncertain`，pending 期间的后续普通 Commit 以具名 ledger sentinel `ErrArchiveMaintenancePending` 拒绝（`ErrCommitUncertain` 在装配侧归为不确定结果并终止回合，pending 是已知的可重试状态，装配按可重试失败落 failure-notice）；walk 结束完成维护，失败则关闭重开按 manifest 收敛。已落值保持发布，但不得把 deferred 当作 success。
- **摘要不做字节控制**：模型 gist 由压缩租约的采样参数约束；机械折摘要进入投影时仍按现有 `mappedSummaryRunes` 行截断，不保留独立预算参数。
- **默认归档**：ledger 单一 helper 对路径先 `Abs`/`Clean`，缺省派生 `<path>.archive`，落在引擎唯一开点 `OpenAtomicStore`（`OpenTier`、`migrate.go`、`scripts/fold-cold-root` 开 journal 均经此；只对持有归档面的 journal/localfile tier 生效），`MemoryPlanOf` 与直写 `OpenTier` 共用；显式同根两处均 `ErrArchiveConfig`，不得复用 `ErrMemoryDeclaration`。`ErrMemoryDeclaration` 继续承载既有空声明、半 storage tier、agent 与顶层 tier 冲突、engine 冲突、engine 无 store 等 memory 声明错误，并承载 memory agent 缺正数 `context_window`，不得收窄为只用于缺 `context_window`。
- **过程门减法**：保留能抓正确性/结构/覆盖的门；DoD 记账与归档前流程门及其消费者退出 CI，事件变异 P0 改指仍存在的生产测试或门、P8 随摘要预算删除（二者由 01.104 落定），P1–P7 的 evidence_ref 由 03.302 改指；登记表自测不证明击杀，击杀由 CI 的 `--all --json --out` 或 03.302 的真实变异证据承担。

## D8 独立审

历史轮次的阻断项及报告 SHALL 原样保留；独立审可随 S5 修复迭代，每轮只读审查当前规划与证据，不 rewrite 历史轮次。只有末轮 frontier 为空且 verdict 为“放行”才可进入 F，F 只认末轮；各轮报告与 [acceptance/verification/history/](acceptance/verification/history/) 中的旧轮次仅作取舍证据。当前轮次、verdict 与下一步只记在 [ORCHESTRATION.md](ORCHESTRATION.md) 四、台账，不写入设计或规格。
