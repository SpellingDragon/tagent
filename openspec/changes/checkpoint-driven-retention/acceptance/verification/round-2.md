# checkpoint-driven-retention 独立语义审查（round 2）

verifier: 独立审查者 ≠实施者；只读

scope: 仅审查 `/Users/pengweiye/Documents/codes/tagent` 的 `openspec/changes/checkpoint-driven-retention` 当前工作树，基线为 `origin/main=ab894c510d54723135c2ac72e226e7552649cf55`。下文路径均相对该仓库根。未修改产品代码、测试、规划、规格、账目或 git 状态；唯一写入为本报告。

inputs: 先读当前 `acceptance/verification/round-1.md`，再读顶层 proposal/design/tasks/ORCHESTRATION/orchestration spec、01/02/03 三域 proposal/design/tasks/specs/closure/derived、`acceptance/claims.tsv`、W0 红日志与工作树新增/修改的相关测试，并用 Read/Grep 与只读 git 核对基线源码。round-1 13 项核对：1 framework/session 恢复边界已闭合；2 门禁删除消费者与 P0–P7 已纳入；3 完整地址仅部分闭合，见 H1；4 判定时 FoldWindow 快照及恢复旧 judgment 语义已闭合；5 active walk 改为 pending 不报 success、拒后续 Commit、walk 结束收尾，未发现新增死锁或第二磁盘真相；6 一级 orchestration spec 已去除产品合同重复；7 closure 三锚已与 tasks 字面对齐且当前引用锚存在，语义残余见 M1/M3；8 T1 已删除手工 CheckpointSession 且红因合格，残余见 M2；9 ledger 单一 helper、Abs/Clean、两处 ErrArchiveConfig 已闭合，残余见 M3/M5；10 plugin_catalog_test 与 P0 已纳入触碰集；11 Run.Checkpoint 已列显式管理例外，但遗漏 CheckpointSession，见 M4；12 四个热参数已改；13“整包发送但投影先受装配上限”已改。W0 日志均为具名行为 FAIL：T1 三次命中关闭前出现 run 级切面，T3 三次命中 36 秒内新增 checkpoint；非编译失败、零匹配或手工补 checkpoint。

not-given: 未提供 W1–W4 实施 diff、绿日志或最终归档态；按禁令未运行 go test/build/长测、网络或上传，未读取 `examples/wechat-bot/.wechat-config/data`。恢复与并发结论为基线源码静态可达性推演，不作运行认证。

commands:
- `git rev-parse HEAD; git rev-parse origin/main` exit=0；两者均为 `ab894c510d54723135c2ac72e226e7552649cf55`
- `git diff --name-status ab894c51 -- api assembly runtime memory scripts/gates golden .github tests/integration/retention examples/wechat-bot/tagent.yaml` exit=0；审计面产品源码无 diff，仅测试与 `scripts/gates/doc_budget.json`
- `git ls-files --others --exclude-standard -- tests/integration/retention tests/integration/execution/long_context_removed_test.go` exit=0；确认两个未跟踪测试文件
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh review openspec/changes/checkpoint-driven-retention` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh closure openspec/changes/checkpoint-driven-retention/changes/01-config-surface` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh closure openspec/changes/checkpoint-driven-retention/changes/02-checkpoint-retention` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh closure openspec/changes/checkpoint-driven-retention/changes/03-gates-and-specs` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh claims openspec/changes/checkpoint-driven-retention s5` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh verify openspec/changes/checkpoint-driven-retention s5` exit=0
- `openspec validate checkpoint-driven-retention --strict --no-interactive` exit=0

findings:
* **High — round-1 High3 仅收口到 SessionFolds/pending，产品、gist、session checkpoint 快照与 owner 仍回落到 session/最小 agent，且 02.202 触碰集不足以实现完整地址。** `openspec/changes/checkpoint-driven-retention/changes/02-checkpoint-retention/tasks.md:5`、`openspec/changes/checkpoint-driven-retention/changes/02-checkpoint-retention/specs/session-checkpoint-material/spec.md:89`。源码 `assembly/compress_consumer.go:80-113,317-339,578-616,625-642` 的 `compressSessionSource`/`compressProductStore` 仍按 session 取地址，`FileCompressProduct`、`HoldsCompressProduct` 仍调 `agentOfSessionLocked`；`assembly/summary_gist.go:33-36,69-81` 的 gist 同样取最小 agent；`assembly/checkpoint.go:496-519` 的会话切面用 `checkpointOwnerLocked()` 而非 `addr.AgentID`，并向 `SnapshotSessionState` 只传 session，`assembly/checkpoint.go:1406-1411` 又按 session 纳入同 session 的全部 agent。`runtime/state/checkpoint.go:113,410-423` 的 snapshot 接口也没有 agent/partition。尤其 `ageFoldSessions` 同时实现 `SessionFolds` 与 `compressSessionSource`，二者同名 `SessionOf` 的返回类型不同；只按任务改前者会直接造成接口不可满足。后果是同 session 的 B 即使刷新了自己的 window，product/gist/checkpoint 仍可落到 A，会话切面也可混入另一 agent。建议把完整 `event.Address` 贯通到 consumer source/product store、summaryGists、StateRegistry session snapshot 与 checkpoint owner/filter，扩充 ORCHESTRATION 的 02.202 触碰集，并让 shared-session 锚同时断言 product owner、gist 所用模型与 checkpoint 切片隔离；持久存储仍保持 partition+session。
* **High — 01.101 的硬门依赖 01.103 才删除的第五键，W1 无法按声明顺序转绿。** `openspec/changes/checkpoint-driven-retention/changes/01-config-surface/tasks.md:3,5`、`openspec/changes/checkpoint-driven-retention/design.md:23-29`、`api/config/decode_test.go:672-676`。01.101 只负责删四个键，却把 `TestRemovedBudgetKeysAreUnknown` 列为必跑负锚；当前该测试已包含 `long_context_tokens`。该键到 W2 的 01.103 才删除，01.103 反而写“扩一例”。因此 01.101 要么越出叶边界提前删第五键，要么必红，继而阻塞 01.104/02.202。建议拆出四键用例供 01.101，第五例由 01.103 启用；或正式调整删除归属与 D3/ORCHESTRATION 依赖。
* **Medium — `TestFoldBelowThresholdRequestsNoCheckpoint` 的 checkpoint 负断言恒真，不能作为 02.202 的 checkpoint 负锚。** `assembly/facts_test.go:2404-2409`；`assembly/run.go:2556-2562,2595-2596` 明确说明 `SessionFacts` 排除 checkpoint。测试从 `run.SessionFacts(addr)` 统计 `TypeCheckpoint`，结果必然为零；它只真实证明了“无 compress request”，没有证明“无 session checkpoint”。建议像 T1 一样从持久索引加 body 读 checkpoint，或拆出独立持久化负锚。
* **Medium — T1 仍只校验累计 checkpoint 数，未把新切面绑定到每次 fold，可能掩盖后续 fold 不再自动切面。** `tests/integration/retention/symptom_anchor_test.go:116-131,297-316`、`openspec/changes/checkpoint-driven-retention/changes/02-checkpoint-retention/tasks.md:3,7`。`anchorAwaitSessionCheckpoints` 只判断 `len(mine) >= folds`，不比较上一 fold 后的 checkpoint key 集合；第一次 fold 若落下两个会话切面、第二次 fold 不再落切面，后续归档、热卷与最早事实断言仍可能通过。建议在每个串行 fold 边界记录 key 集合并要求新增 owner 正确的切面；若允许请求合并，应明确合并条件并改用与之匹配的判据。
* **Medium — C5 的 `MemoryPlanOf` 缺省归档半链没有有效断言，当前消费者锚只证明 type/root。** `openspec/changes/checkpoint-driven-retention/acceptance/claims.tsv:6`、`openspec/changes/checkpoint-driven-retention/changes/01-config-surface/tasks.md:3`、`assembly/host_document_test.go:176-186`。αᶜ 调用了 `MemoryPlanOf`，但未断言 `storage.ArchiveRoot` 等于规范化后的 `<path>.archive`，也没有经过 ledger helper/OpenTier；01.101 验证面未包含 claims 点名的 `TestMemoryPlanDerivesArchiveRootAndRequiresContextWindow`。因此只实现直写 `OpenTier` 的默认派生、遗漏 `MemoryPlanOf` 仍可通过当前叶验证。建议在合成 YAML 锚中断言 plan 的规范化 ArchiveRoot，或把 claims 锚正式落入 01.101 任务与验证命令。
* **Medium — 显式管理例外只列 `Run.Checkpoint`，遗漏同样公开且任务明确视为管理 API 的 `Run.CheckpointSession`。** `openspec/changes/checkpoint-driven-retention/changes/02-checkpoint-retention/specs/session-checkpoint-material/spec.md:5`、`openspec/changes/checkpoint-driven-retention/proposal.md:14`、`openspec/changes/checkpoint-driven-retention/changes/02-checkpoint-retention/tasks.md:4`；源码 `assembly/checkpoint.go:477`。任务已写“显式 `CheckpointSession()`/`Checkpoint()` 仅用于管理 API/filer 机制测试”，但 canonical spec 只豁免前者，留下“运行期只由折叠/关闭产出”与公开会话管理入口之间的第二种读法。建议把两个显式入口一并列例外，或收窄公开 API；不得用任一管理调用证明自动接线。
* **Medium — `ErrMemoryDeclaration` 被规范成“只用于缺 context_window”，与既有通用 memory 声明错误契约冲突。** `openspec/changes/checkpoint-driven-retention/changes/02-checkpoint-retention/specs/hot-log-bounds/spec.md:52`、`openspec/changes/checkpoint-driven-retention/changes/01-config-surface/tasks.md:3`；源码 `assembly/run.go:3446-3450,3489-3552`。该 sentinel 目前还覆盖空 declaration、半 storage tier、agent/top-level tier 冲突、engine 冲突及 engine 无 store；计划未给出这些错误的新分类或迁移测试。若本意只是“归档配置错误不得复用 ErrMemoryDeclaration”，应收窄文字；若真要全局唯一用途，则需列出替代错误族与全部调用方/测试迁移。

frontier:
* H1：完整地址尚未覆盖 product/gist/state snapshot/checkpoint owner，且 02.202 触碰集不足。
* H2：01.101 硬门包含 01.103 才删除的 `long_context_tokens`，波次依赖自相阻塞。
* M1–M5：负锚、证明面、显式管理例外与错误契约需随规划修订；结构门全绿不消除这些语义偏差。

verdict: 阻断
