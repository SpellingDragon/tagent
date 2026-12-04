# ORCHESTRATION · checkpoint-driven-retention

## 一、结论

只保留 `context_window` 一个容量旋钮。五个配置键统一由 01.101 删除；两个 checkpoint 节奏常量、请求预算门、长上下文熔断机制与 `FuseLimits.LongContextTokens`、run 级折叠切面分别由所属叶删除。生产自动 checkpoint 运行期只落会话级切面，进程关闭落 run 级收尾；framework 与会话切面恢复所有权分离，折叠链按完整 `event.Address` 确权并贯通 product、gist、pending、session snapshot 与 checkpoint owner/slice，判定与执行共用 `FoldWindow` 快照。每个成功返回的 checkpoint 批封段并搬走除最新封段外全部，维护 pending 时该批返回 `ErrCommitUncertain` 而非 success、后续普通 Commit 以具名 `ErrArchiveMaintenancePending` 拒绝；归档缺省 `<path>.archive`（helper 落在引擎开点 `OpenAtomicStore`，`OpenTier` 复用），同根错误使用 `ErrArchiveConfig`。配置变更经 `config_change(binding)` 事件消费后即时刷新存量会话窗口。

## 二、编排四问

### 次序与触碰集

| 波次 | 叶 | 触碰集 | 前置 |
|---|---|---|---|
| W0 | 02.200 | `tests/integration/retention/symptom_anchor_test.go`、`changes/02-checkpoint-retention/acceptance/red/` | 无 |
| W1 | 01.101 | `api/config/*`、`assembly/{host_document,host_reload,host,run,request,age_fold,plugin_catalog,compress_consumer,summary_gist,facts,skeleton_assert,checkpoint}.go`、`memory/replay/*`、`memory/ledger/{config,atomic_store}.go` 及 ledger 配置测试、已预置锚 `api/config/decode_test.go` 与 `assembly/host_document_test.go`、`assembly/host_delivery_test.go`（去 `ReplayWindow` 引用）、example yaml、`examples/wechat-bot/cmd/bench-bridge/config.go`、`examples/contract/assembly/SessionFolds_example.go`、引用被删符号的测试（含 `examples/wechat-bot/*_test.go` 的已删键字面与同名本地字段；排除预置锚表已登记的 `tests/integration/retention/symptom_anchor_test.go`） | 02.200 重红 |
| W2 | 01.102 | `assembly/request.go`、`runtime/agent/{request_assembly,loop}.go`、已预置锚 `assembly/request_test.go`、αᶜ 所在 `assembly/host_delivery_test.go` 及预算符号测试 | 01.101 |
| W2 | 01.104 | 新 `assembly/replay_window.go`/`replay_window_test.go`、`assembly/{plugin_catalog,plugin_catalog_test,facts,host_reload}.go`、已预置锚 `assembly/hotupdate_generation_test.go`、`golden/runtime/plugin_mounts.json`（仅在 `check_plugin_mounting.py` 要求登记时）、`scripts/gates/check_event_integrity_mutations.py`（P0 的 7→8 与 evidence_ref、P8 删除，以及 `MUT-EVID-04` 在 `assembly/request.go` 的锚重写） | 01.101、01.102（αᶜ 依赖预算门删除）；排在 01.103 之前 |
| W2 | 01.103 | `runtime/agent/{fuse,loop,request_assembly}.go`、删 `tests/integration/execution/long_context_fuse_test.go`、已预置锚 `tests/integration/execution/long_context_removed_test.go`、长上下文/挂审测试及引用 `FuseLimits.LongContextTokens` 的 `assembly/*_test.go`、`runtime/agent/*_test.go`、`tests/integration/execution/*_test.go` | 01.102；次序上在 01.104 之后 |
| W2 | 02.202 | `assembly/{age_fold,compress_consumer,summary_gist,checkpoint,host_delivery,host_delivery_checkpoint,checkpoint_inputs,compress_checkpoint,facts,skeleton_assert,request}.go`、`runtime/state/checkpoint.go`、`runtime/agent/{loop,request_assembly,skeleton_assert}.go`（notice 读路径与 `RequestChain`）、`examples/contract/{assembly/SessionFolds_example.go,runtime_agent/NoticeFeed_example.go}`、`assembly/{facts,compress_consumer,checkpoint,host_delivery,host_delivery_checkpoint,compress_checkpoint,summary_gist,request}_test.go`、`runtime/state/checkpoint_test.go`、`tests/integration/host/{compress_pipeline,request_boundary}_test.go`、`RequestChain` 字面构造方所在的 `tests/integration/{history,learning,acceptance,execution}` 测试及完整地址/同代快照/旧 compress slice 恢复/notice 读面测试 | 01.101、01.103（01.104 经 W2 串行传递） |
| W2 | 02.201 | `assembly/{checkpoint,run,facts,compress_consumer}.go`、`assembly/{checkpoint,task_checkpoint}_test.go`、多会话恢复测试、提交函数全部调用方 | 01.102、01.103、01.104、02.202 |
| W3 | 02.203 | `memory/ledger/{journal_kv,journal_segment,archive,archive_read,config}.go`、`memory/ledger/*_test.go`、`assembly/{checkpoint,run,read}_test.go`、`assembly/symptom_anchor_recovery_test.go`、`scripts/recover-kv/main_test.go`、`tests/integration/learning/chain_export_test.go`、`tool/recall/get_public_test.go`、active-walk 维护测试 | 01.101、02.201 |
| W3 | 02.204 | `memory/ledger/journal_test.go`、`tests/integration/retention/` | 02.203、02.201、01.102 |
| W4 | 03.301 | `scripts/gates/{check_window_bounds,test_check_window_bounds}.py`、`golden/runtime/window_bounds.json` | 01.101、01.102、01.103、02.201 |
| W4 | 03.302 | `golden/runtime/{dod_predicates,schema_allowlist}.json`、`scripts/gates/{check_dod_coverage,test_check_dod_coverage,check_concept_budget,check_runtime_plan,test_check_runtime_plan,test_check_runtime_workflow,check_event_integrity_mutations}.py`、`scripts/gates/lint.sh`、`scripts/gates/archive-preflight.sh`、`scripts/codetools/dottedrefs.go`、`scripts/gates/{race_check.sh,test_race_check.sh,preflight.sh}`、`.github/workflows/ci.yml` | 01.101、01.102、01.103、01.104、02.201、02.203；验证前置 03.301 |
| W4 | 03.303 | `openspec/specs/**`、`openspec/changes/checkpoint-driven-retention/specs/**`、`openspec/changes/checkpoint-driven-retention/changes/**/specs/**`、`docs/**`、`CHANGELOG.md`、example README、`examples/wechat-bot/*.yaml`、`golden/runtime/spec_hygiene.json`、`scripts/gates/doc_budget.json` | 01.102、01.103、01.104、02.201、02.202、02.203、03.302 |

### 授权

- 白名单精确到上表；超出即上报。代码叶派 `openspec-apply` 子代理；该类型不可用时由 `general-purpose` 代行，派发令不变。
- 每叶写后 `grep`/`wc` 实证落盘；build/test 与 commit 永不串联。
- 每个写 Go 的叶在验证前 MUST 运行 `bash -o pipefail -c 'files=$( { git diff HEAD --name-only --diff-filter=ACM -- "*.go" && git ls-files --others --exclude-standard -- "*.go"; } | sort -u ) || exit 1; out=$(printf "%s\n" "$files" | xargs -r gofmt -l) || exit 1; test -z "$out"'` 与 `go run ./scripts/comment_policy . examples/cli-host examples/wechat-bot`；git/管道/命令替换非零、非空格式输出或扫描集/基线不等即本叶红，由该叶修复，不得推迟到无权修改的文档叶。
- 本轮不提交、不推送；归档需用户明示，F 勾选先于 archive。
- 不动外来未跟踪面；不读、不写 `examples/wechat-bot/.wechat-config/data`；不改冻结归档。
- 前置差异基线在 [acceptance/baseline/](acceptance/baseline/)；[acceptance/verification/](acceptance/verification/) 与 [acceptance/verification/history/](acceptance/verification/history/) 中的各轮审报告只作证据，不改写、不追加历史轮次。
- 工作树已预置的测试锚按下方[台账](#四台账)的预置锚表归属：所属叶只转绿、不重复定义；未登记的预置锚按越域触碰处理。

### 凭据

全部测试 keyless，不触外部 API。验收输出写各域 `acceptance/red`、`acceptance/green`。S5 独立审可随修复迭代；历史轮次的 frontier、verdict 与报告原样保留，当前轮次状态只记在下方[台账](#四台账)；只有末轮 frontier 为空且 verdict 放行才进 F，F 只认末轮。
- `doc-budget` 与 `claims` 候选检出 SHALL 从 `HEAD` 建临时 worktree/archive，应用当前 tracked diff，并复制本变更未跟踪文件与新增测试；排除外来未跟踪面（interview skill 目录、`no_prefix_criterion`/`runtime_budgets` 伴生文件、四份既往归档）与 `config-surface-normalization`/`event-driven-consumption` 的既有归档 diff，不 commit；claims 验证器会临时 patch 工作树，MUST 只在候选检出运行。03.303 的 `test_check_doc_budget.py`/整条 `lint.sh`、F2 的独立 `check_doc_budget.py` 与 F4 归档后检查 MUST 在同一候选检出规则上执行。

### 释放

| 锁 | 持有者 | 等待表 | 释放条件 |
|---|---|---|---|
| `assembly/run.go` | 01.101 | 02.201 | 02.201 四前置均验证后派发 |
| `assembly/checkpoint.go` | 01.101 | 02.202 → 02.201 → 02.203 | 01.101 验证后派 02.202；02.202 验证后派 02.201；02.201 验证后派 02.203 |
| `assembly/age_fold.go`、`assembly/compress_consumer.go`、`assembly/compress_consumer_test.go`、`assembly/facts_test.go`、`assembly/skeleton_assert.go` | 01.101 | 02.202 → 02.201 | 01.101 验证后派 02.202；02.202 验证后随 02.201 其余前置释放 |
| `assembly/host_delivery_test.go` | 01.101 | 01.102 → 02.202 | 01.101 去 `ReplayWindow` 引用；01.102 改写 αᶜ 整包断言；02.202 完整地址/notice 断言后释放 |
| `assembly/host_delivery.go` | 02.202 | 无 | 02.202 验证后释放 |
| `assembly/summary_gist.go`、`assembly/summary_gist_test.go` | 01.101 | 02.202 | 01.101 验证后派 02.202；02.202 验证后释放 |
| `assembly/facts.go` | 01.101 | 01.104 → 02.202 → 02.201 | 01.101 验证后派 01.104；01.104 验证后派 02.202；02.202 验证后随 02.201 其余前置释放 |
| `assembly/request.go` | 01.101 | 01.102 → 02.202 → 02.201 | 01.101 验证后派 01.102；01.102 验证后随 02.202 其余前置释放（`RequestChain` 字段变更时 `AttachReplay` 随动）；02.202 验证后随 02.201 其余前置释放 |
| `assembly/host_reload.go` | 01.101 | 01.104 | 01.101 验证后派 01.104；01.104 验证后释放 |
| `runtime/agent/loop.go` | 01.102 | 01.103 → 02.202 | 01.102 验证后派 01.103；01.103 验证后派 02.202（notice 读路径），02.202 验证后释放 |
| `runtime/agent/request_assembly.go` | 01.102 | 01.103 → 02.202 | 同 `loop.go`：`RequestChain` 声明随 02.202 的完整地址改动，不与 01.102/01.103 并发 |
| `assembly/plugin_catalog.go` | 01.101 | 01.104 | 01.101 验证后派 01.104 |
| `assembly/plugin_catalog_test.go` | 01.104 | 无 | 01.104 验证后释放 |
| `scripts/gates/check_event_integrity_mutations.py` | 01.104 | 03.302 | 01.104 的 P0 更新与 P8 删除验证后，03.302 前置齐时派发 |
| `memory/ledger/config.go` | 01.101 | 02.203 | 01.101 验证后随 02.203 其余前置释放 |
| `assembly/checkpoint_test.go` | 01.101 | 02.202 → 02.201 → 02.203 | 01.101 验证后派 02.202；02.202 验证后派 02.201；02.201 验证后派 02.203 |
| `runtime/state/checkpoint.go` | 02.202 | 无 | 02.202 验证后释放 |
| `window_bounds.json` | 01.101、01.102、01.103、02.201 | 03.301 | 四者均验证后派 03.301 |

## 三、明细

- 症状 T1–T9 与承载叶见 [design.md](design.md) D5；删除/保留清单见 D6；关键取舍见 D7。
- `context_window` 是容量声明，不是预算门；binding 事件消费后即时刷新 scoped `replayEntry.window`，projection 不动。五个旧配置键统一由 01.101 删除；01.103 只删长上下文熔断机制与 `FuseLimits.LongContextTokens`。
- 生产自动 checkpoint 只有会话级；显式 `Run.CheckpointSession` 与 `Run.Checkpoint` 均为管理 API，不是自动触发证据；进程关闭的 run 级切面是任务、邮箱切片的唯一自动落盘点。
- framework cut 与 session cut 的恢复所有权分离；无 framework cut 全量索引回放。折叠链按完整 `event.Address` 确权，source/product store、gist、consumer pending、session snapshot 与 checkpoint owner/slice 均按完整地址过滤，存储仍按 partition+session 隔离。
- compress checkpoint wire 按地址保存并新增 `agent`，保留 `session`；checkpoint 键、事实身份与链格式不变。旧 compress slice 缺 `agent` 时，会话切面从 checkpoint `Owner.AgentID` 归属，framework 切面只从同一 checkpoint 的 projection slice 的 session→agent 映射归属；两者都必须唯一且 session 一致，否则以 `ErrCheckpointUnreadable` 拒 boot，禁止猜最小 agent。
- live compress request 携带判定时 `FoldWindow` 快照；恢复时无快照的旧 judgment 按当前声明重判或跳过。
- 折叠链按完整 `event.Address` 确权并贯通 product、gist、pending、session snapshot、checkpoint owner/slice 与 notice 读面（`RequestChain` 携带完整地址，`loop.go` 以 `inv.Address` 构造）；T8 同时断言 B 的 notice 边界与 notice 事实不读 A 投影。
- 成功返回的 checkpoint 批之后热窗恒为“一个封段 + 开段”；维护 pending 时该批报 `ErrCommitUncertain`，后续普通 Commit 以具名 `ErrArchiveMaintenancePending` 拒绝（装配按可重试失败落 failure-notice），walk 结束完成维护，重开按 manifest 收敛。
- 归档根由 ledger 单一 helper 派生，落在引擎唯一开点 `OpenAtomicStore`，`MemoryPlanOf` 与直写 `OpenTier` 共用；路径先 `Abs`/`Clean`，同根两处均 `ErrArchiveConfig`，不得复用 `ErrMemoryDeclaration`。`ErrMemoryDeclaration` 继续承载既有空声明、半 storage tier、agent 与顶层 tier 冲突、engine 冲突、engine 无 store 等 memory 声明错误，并承载 memory agent 缺正数 `context_window`。
- 门禁保留三挂点、死生产者、race、严格解码；删 DoD 覆盖门、CI 归档前流程门及全部消费者；窗口登记表改冻结门。事件变异 P0（7→8）、P8 删除与 `MUT-EVID-04` 锚重写由 01.104 落定，P1–P7 的 evidence_ref 由 03.302 改指；登记表自测不证明击杀，击杀由 CI 的 `--all --json --out` 或 03.302 的真实变异证据承担。
- T1 判据为切面覆盖：每个 fold 记录其 product 事实的 partition/seq，要求存在 owner 正确的会话切面且 cut offset ≥ 每个 fold 的 product 位置；同一 filer 唤醒内多个 fold 可共享一条 cut；关闭前仍无 run 级切面。
- 崩溃启动与归档读不随历史增厚：会话 cut 与 framework cut 由一次索引遍历同时陈述（`newestCuts`），恢复直接使用该遍历的引用；投递与投影的重放界取活动会话最新 cut 的逐分区最小值，任一活动会话无切面即读全史；任务切片的尾只在切片自带 payload 时计算（`Seat` 在无 payload 时读整日志，尾不被使用）。归档点读先查已校验段索引、未命中不开段文件，单键读经「键→最新语句」定位表只咨询陈述段（段陈述任一字段重述即重新陈述），前缀读按定位结果读段，只枚举键的 commit order 遍历在归档段直接带出值（整帧本就已读入）。

### round-13 审核包络（R41）

- 待验声明：round-12 唯一 blocker r12 N1 已关闭；Go 格式守卫通过 `pipefail`、`&&` 与显式赋值失败退出传播 git/管道/命令替换错误，对正常、删除、未格式化三类输入均不假绿。doc_budget、Scenario、台账沿用通过结论，只做机器回归。
- 本批触碰集 T：`ORCHESTRATION.md` 的 Go 静态门守卫与 S5 台账；受影响语义单元为格式门的退出码/空输出判据和当前轮次状态。
- 不变量：`bash -o pipefail` 生效；两个 git 命令以 `&&` 连接，任一失败使分组与管道失败；`files`/`out` 赋值失败显式 `exit 1`；`git diff HEAD --diff-filter=ACM` 排除删除项；`gofmt -l` 输出必须为空；`comment_policy` 扫描集仍为 `.`、`examples/cli-host`、`examples/wechat-bot`；守卫归写 Go 叶，不压给 02.204/03.303。
- 显式排除：产品代码行为、运行测试、外来未跟踪目录、doc_budget 授权、其余已通过规划项；范围外项只列 observations。
- 探针预算：最多四个代表——正常已格式化文件、已删除 Go 文件、未格式化 Go 文件、git 失败；只验证退出码与输出，不跑 Go 测试。
- 收敛判据：包络全覆盖有凭据、frontier 空、r11 N1 根因关闭、observations 逐条处置。

## 四、台账

| 阶段 | 状态 | 证据/下一步 |
|---|---|---|
| S5 | 放行 | round-13 frontier 空、convergence 全绿；r11/r12 同根因已关闭，未触发第三振；O1 处置为使用技能绝对路径 `validate.sh`，O2 处置为探针预算改为四类；`doc_budget` baseline 上调与 `raises` 仍待用户明示，未授权则 03.303 停在 ◉；round-6 原字节移入 `acceptance/verification/history/round-6-angle-brackets.md`；主线程复核不作放行凭据 |
| W0 | 已红 | `acceptance/red/T1.log`、`T3.log`；T1 三次命中“关闭前出现 run 级切面”，T3 三次命中“36s 内出现新 checkpoint” |
| W1 | 已绿 | 01.101：五键删除、`context_window` 接任、归档根单一 helper、摘要预算级联、部署 YAML 与 wechat smoke vet 均通过；下一叶 01.102 |
| W2 | 已绿 | 01.102、01.104、01.103、02.202、02.201 已绿；02.201 的 6 个触发/恢复锚、T3、vet、gofmt、comment_policy 与残留 grep 均通过；下一叶 02.203 |
| W3 | 已绿 | 02.203、02.204 已绿；T1/T3/T5 与归档负锚通过，绿证据在 `changes/02-checkpoint-retention/acceptance/green/T1-T3-T5.log`；长成本锚在 F2 冻结树执行 |
| W4 | 已绿 | 03.301、03.302、03.303 已绿；候选树完整 lint 通过，doc_budget 压回并锁步至 243/23554（未上调），主 spec/hygiene/godoc/词汇/链接门均通过；S6 完成，进入 F1–F3 |
| F | F1–F3 已绿 | round-14 的 F14-1..F14-5 与 history/soak 红项已收口，C1–C16 红日志来自逐条变异捕获；F2 首轮修复不确定提交占槽、会话切面任务账户回退、测试重试/读视图竞态、归档 manifest→promote 读窗口、boot 墙钟非确定性与长跑历史探针；252 代锚 556.49s 通过，control median 0.995、held p10 5.793 对 control p90 1.141，计数面为 verdict、commits 墙钟增长列 observation；claims 与 round-15 verify 均 exit 0；CI 收口：event-long 256/32768 分片与 race(2) 暴露的崩溃启动、归档读随历史增厚已修复（本地 race 同口径启动 66.1s→8.6s@gen9、70.1s→8.1s@gen10；252 代锚 170.89s 通过且计数面判据不变），CI 等价 `go test ./... -short -p 4`、ledger/assembly race、host 集成、examples、smoke、lint、race 名册自测复跑均通过；F4 仍需明示 |

### 预置锚

工作树已存在、尚未入基线的测试锚。所属叶只转绿、不重复定义；各叶任务行以“已预置”标注，真正新增的锚标“新增”。

| 文件 | 锚 | 归属叶 | 当前红因 |
|---|---|---|---|
| `api/config/decode_test.go` | `TestRemovedBudgetKeysAreUnknown` | 01.101 | 五键仍可解码 |
| `assembly/host_document_test.go` | `TestHostDocumentDecodesDeployedYamlWithoutRemovedKeys`、`TestDeployedYamlDecodesAfterKeyRemoval` | 01.101 | plan 的 `ArchiveRoot` 为空；部署 yaml 仍有 `replay_window:` 活键 |
| `assembly/request_test.go` | `TestProjectionBudgetStillTruncates` | 01.102 | 预算门拒发（本叶固定“折叠未完成”前提） |
| `assembly/hotupdate_generation_test.go` | `TestContextWindowHotChangeAppliesToLiveSession`、`TestNonBindingConfigChangeLeavesWindows` | 01.104 | `context_window` 热更不进 binding / window=0 |
| `tests/integration/execution/long_context_removed_test.go` | `TestLongContextFuseRemoved` | 01.103 | 基线绿；删除的红证据由既有 `TestLongContextFuse` 承担 |
| `assembly/facts_test.go` | `TestFoldBelowThresholdRequestsNoCheckpoint` | 02.202 | window=0 |
| `tests/integration/retention/symptom_anchor_test.go` | `TestSymptomAnchorDefaultDeploymentKeepsOneSealedInterval`、`TestSymptomAnchorNoFoldNoCheckpoint` | 02.200（红）/ 02.204（绿） | 关闭前出现 run 级切面 / 35s 内出现新 checkpoint（cadence） |
