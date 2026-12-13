# Design: storage-purity-and-runtime-decomposition

## D1 症状与修法

| 症状编号 | 用户原话 | 修法路径 | 承载叶 |
|---|---|---|---|
| S1 | 会话物理目录已分家但读写与未答尾扫描仍跨全仓会话枚举，openSessionHistory 急切整文件读入且把中间帧损坏误当短尾截断，冷启动无条件打开全部休眠会话热 WAL | 单一真源契约与门禁约束 | `01-scoped-storage-and-lazy-boot#01.101`, `01-scoped-storage-and-lazy-boot#01.102`, `01-scoped-storage-and-lazy-boot#01.103`, `06-coherence-and-contract-sync#06.602` |
| S2 | api/plugin.Instance 同时维持 Port() 与 Material() 两套契约读面，保留不必要的向后兼容双轨 | 单一真源契约与门禁约束 | `02-plugin-material-convergence#02.201`, `02-plugin-material-convergence#02.202`, `06-coherence-and-contract-sync#06.601`, `06-coherence-and-contract-sync#06.602` |
| S3 | 上下文应在尾部注入动态上下文，动态上下文包括系统提示词、可用插件（tool、skill）、任务执行情况与环境注入块，前部仅保留历史会话前缀且下线 environment_block 开关 | 单一真源契约与门禁约束 | `03-tail-dynamic-context#03.301`, `03-tail-dynamic-context#03.302`, `03-tail-dynamic-context#03.303`, `06-coherence-and-contract-sync#06.601`, `06-coherence-and-contract-sync#06.602` |
| S4 | 混合检索 vectorLeg 每次查询对全部不可变候选事件现算嵌入向量，缺少以事件存活身份为权威的纯派生内存缓存 | 单一真源契约与门禁约束 | `04-derived-vector-recall#04.401`, `04-derived-vector-recall#04.402`, `06-coherence-and-contract-sync#06.602` |
| S5 | 组合根 assembly/ 堆叠压缩折叠、交付义务结算与检查点恢复三大领域引擎，需在零概念预算抬升下拆解下沉并完成全域契约同步 | 单一真源契约与门禁约束 | `05-assembly-subsystem-extraction#05.501`, `05-assembly-subsystem-extraction#05.502`, `05-assembly-subsystem-extraction#05.503`, `06-coherence-and-contract-sync#06.601`, `06-coherence-and-contract-sync#06.602` |

## D2 域表

| 域 | 职责 | 依赖 | 被依赖方 | 接口面 | 禁止 |
|---|---|---|---|---|---|
| 01-scoped-storage-and-lazy-boot | 按 durable.Scope 隔离存储读写与热索引尾扫描、流式定点读历史且中间损坏零截断、冷启动按框架切点水位跳过静态休眠会话 WAL | 无 | 05-assembly-subsystem-extraction | memory/ledger.OpenTier / FileSegmentStore.CommitFact / assembly.Assemble | 禁止跨会话范围盲扫兄弟会话日志、禁止在中间帧损坏时截断 history.log、禁止 memory/ledger 反向导入 assembly |
| 02-plugin-material-convergence | 将 api/plugin.Instance 收口为 Name() + Material() 单一契约，删除全仓生产插件及范例中的冗余 Port() 兼容双轨 | 无 | 03-tail-dynamic-context | api/plugin.Instance / api/plugin.NewFlow / assembly.Boot | 禁止保留 Port() 兼容读取分支或默认策略推导、禁止 api/plugin 反向依赖 assembly |
| 03-tail-dynamic-context | 零兼容移除 environment_block 开关，将系统提示词、可见技能正文、可用插件清单、未结任务执行情况与 Pipeline.InjectEnvironment 统一迁入请求尾部常驻 RoleSystem | 02-plugin-material-convergence | 05-assembly-subsystem-extraction | api/config.DecodeStrict / assembly.RequestSnapshots / api/plugin.Pipeline.InjectEnvironment | 禁止在配置面保留 environment_block 开关、禁止动态提示词或技能变更扰动前部历史会话前缀、禁止吞掉 EnvironmentInject 错误 |
| 04-derived-vector-recall | 在 StoreSearcher 内建立以存活不可变事件引用和文本摘要为权威的纯内存派生向量缓存，消除重复查询全量重算并严守分区授权 | 无 | 06-coherence-and-contract-sync | memory/search.NewStoreSearcher / StoreSearcher.Search | 禁止落盘第二真相向量文件、禁止缓存 Embed 失败或空向量、禁止跨未授权分区泄露缓存向量 |
| 05-assembly-subsystem-extraction | 将压缩折叠、交付义务账本与检查点恢复三大领域引擎从 assembly/ 下沉至 memory/replay、runtime/compress、runtime/delivery 与 runtime/checkpoint，保持概念预算棘轮零抬升 | 01-scoped-storage-and-lazy-boot、03-tail-dynamic-context | 06-coherence-and-contract-sync | assembly.NewAgeFoldPlugin / assembly.HeldDeliveries / assembly.Assemble | 禁止下沉子包反向依赖 assembly、禁止抬升概念预算棘轮上限（new <= 59, exported_interfaces <= 85）、禁止新建产品文件超过 500 行 |
| 06-coherence-and-contract-sync | 刷新 Godoc API 快照与公开产品面基线、同步 EXTENSIONS/OPERATION/wiki 权威文档，并在公共宿主 Boot 入口完成五大问题域联合回归与全仓门禁验收 | 04-derived-vector-recall、05-assembly-subsystem-extraction | 无 | assembly.Boot | 禁止公开反射面残留已退役 Port 或 EnvironmentBlock、禁止文档增长突破 doc_budget 棘轮 |

## D3 波次表

| 波次 | 工作项 | 并发与合单依据 | 解锁前置 |
|---|---|---|---|
| W1 | 01-scoped-storage-and-lazy-boot#01.101 ∥ 02-plugin-material-convergence#02.201 ∥ 04-derived-vector-recall#04.401 | 拓扑波次自动推导与触碰集合单 | S5 签字与首日红在档 |
| W2 | 01-scoped-storage-and-lazy-boot#01.102 ∥ 02-plugin-material-convergence#02.202 ∥ 04-derived-vector-recall#04.402 | 拓扑波次自动推导与触碰集合单 | W1 前置叶完成落账 |
| W3 | 01-scoped-storage-and-lazy-boot#01.103 ∥ 03-tail-dynamic-context#03.301 | 拓扑波次自动推导与触碰集合单 | W2 前置叶完成落账 |
| W4 | 03-tail-dynamic-context#03.302 | 拓扑波次自动推导与触碰集合单 | W3 前置叶完成落账 |
| W5 | 03-tail-dynamic-context#03.303 | 拓扑波次自动推导与触碰集合单 | W4 前置叶完成落账 |
| W6 | 05-assembly-subsystem-extraction#05.501 | 拓扑波次自动推导与触碰集合单 | W5 前置叶完成落账 |
| W7 | 05-assembly-subsystem-extraction#05.502 | 拓扑波次自动推导与触碰集合单 | W6 前置叶完成落账 |
| W8 | 05-assembly-subsystem-extraction#05.503 | 拓扑波次自动推导与触碰集合单 | W7 前置叶完成落账 |
| W9 | 06-coherence-and-contract-sync#06.601 | 拓扑波次自动推导与触碰集合单 | W8 前置叶完成落账 |
| W10 | 06-coherence-and-contract-sync#06.602 | 拓扑波次自动推导与触碰集合单 | W9 前置叶完成落账 |

## D4 合并规则

### 叶级精确写面

- `01-scoped-storage-and-lazy-boot#01.101`：`memory/ledger/config.go`, `memory/ledger/session_journal.go`, `memory/ledger/session_navigation.go`, `memory/ledger/session_navigation_test.go`, `memory/ledger/tier_facts.go`
- `01-scoped-storage-and-lazy-boot#01.102`：`memory/ledger/atomic_store.go`, `memory/ledger/journal_kv.go`, `memory/ledger/kv_original_store.go`, `memory/ledger/rustviking_kv.go`, `memory/ledger/segment_store.go`, `memory/ledger/session_journal.go`, `assembly/unanswered_chain.go`
- `01-scoped-storage-and-lazy-boot#01.103`：`assembly/checkpoint.go`, `assembly/invoke.go`, `assembly/lazy_session.go`, `assembly/lazy_session_test.go`, `assembly/run.go`, `assembly/run_test.go`, `memory/ledger/session_journal.go`
- `02-plugin-material-convergence#02.201`：`api/plugin/material.go`, `api/plugin/material_test.go`, `api/plugin/observe_duty.go`, `api/plugin/observe_duty_test.go`, `api/plugin/phases.go`, `api/plugin/phases_test.go`, `api/plugin/present_test.go`, `api/plugin/skeleton_assert.go`, `examples/contract/api_plugin/CompressTrigger_example.go`, `examples/contract/api_plugin/EnvironmentInject_example.go`, `examples/contract/api_plugin/FinalPresenter_example.go`, `examples/contract/api_plugin/Governor_example.go`, `examples/contract/api_plugin/Instance_example.go`, `examples/contract/api_plugin/PostCommitObserver_example.go`, `examples/contract/api_plugin/Presentation_example.go`, `examples/contract/api_plugin/RiskAssessor_example.go`, `examples/contract/api_plugin/RiskPolicy_example.go`, `examples/contract/api_plugin/TransformCall_example.go`, `examples/contract/api_plugin/TransformCall_refusal_example.go`
- `02-plugin-material-convergence#02.202`：`features/evolution/governance/policy.go`, `features/evolution/governance/policy_test.go`, `features/evolution/governance/skeleton_assert.go`, `features/evolution/meditation/driver.go`, `features/evolution/meditation/skeleton_assert.go`, `features/rl/lease_observer.go`, `runtime/agent/final_round_planner.go`, `assembly/age_fold.go`, `assembly/compress_consumer.go`, `assembly/facts.go`, `assembly/host.go`, `assembly/host_tools.go`, `assembly/plugin_assembly_test.go`, `assembly/plugin_catalog_test.go`, `assembly/replay_window.go`, `assembly/settle_turn.go`, `assembly/skeleton_assert.go`
- `03-tail-dynamic-context#03.301`：`api/config/config.go`, `api/config/decode.go`, `api/config/fingerprint.go`, `api/config/skeleton_assert.go`, `api/config/source_test.go`, `assembly/host_reload.go`, `scripts/gates/check_concept_budget.py`
- `03-tail-dynamic-context#03.302`：`assembly/request.go`, `assembly/request_test.go`, `runtime/agent/request_assembly.go`
- `03-tail-dynamic-context#03.303`：`assembly/request.go`, `assembly/run.go`, `golden/runtime/scenarios.json`, `tests/integration/acceptance/scenario_age_fixtures_test.go`, `tests/integration/acceptance/scenario_s04_test.go`, `tests/integration/acceptance/scenario_s11_test.go`, `tests/integration/acceptance/scenario_s13_test.go`, `tests/integration/capabilities/critical_calls_hold_through_formal_path_test.go`, `tests/integration/capabilities/formal_loop_enforces_policy_test.go`, `tests/integration/capabilities/governance_test.go`, `tests/integration/execution/plugin_phase_ordering_test.go`, `tests/integration/execution/unified_intake_test.go`, `tests/integration/history/event_integrity_test.go`, `tests/integration/host/environment_block_observation_test.go`, `tests/integration/host/event_integrity_harness_test.go`, `tests/integration/host/mapped_sequence_and_environment_block_test.go`, `tests/integration/host/presentation_provenance_test.go`, `tests/integration/host/projection_assembly_test.go`, `tests/integration/host/request_boundary_test.go`, `tests/integration/host/visible_face_test.go`, `tests/integration/inspection/observation_test.go`, `tests/integration/state/state_owns_pipeline_test.go`
- `04-derived-vector-recall#04.401`：`memory/search/store_searcher.go`, `memory/search/fusion_test.go`
- `04-derived-vector-recall#04.402`：`memory/search/store_searcher.go`, `memory/search/fusion_test.go`
- `05-assembly-subsystem-extraction#05.501`：`memory/replay/fold_view.go`, `runtime/compress/checkpoint.go`, `runtime/compress/consumer.go`, `runtime/compress/gist.go`, `runtime/compress/window.go`, `runtime/compress/window_test.go`, `assembly/age_fold.go`, `assembly/compress_checkpoint.go`, `assembly/compress_consumer.go`, `assembly/compress_mount.go`, `assembly/replay_window.go`, `assembly/run.go`, `assembly/summary_gist.go`, `golden/runtime/architecture.json`, `golden/runtime/durable_truth.json`
- `05-assembly-subsystem-extraction#05.502`：`runtime/delivery/checkpoint.go`, `runtime/delivery/dispatch.go`, `runtime/delivery/facts.go`, `runtime/delivery/facts_test.go`, `runtime/delivery/restore.go`, `runtime/delivery/retry.go`, `runtime/delivery/settlement.go`, `assembly/host.go`, `assembly/host_delivery.go`, `assembly/host_delivery_checkpoint.go`, `assembly/run.go`, `golden/runtime/architecture.json`, `golden/runtime/durable_truth.json`
- `05-assembly-subsystem-extraction#05.503`：`runtime/checkpoint/anchored.go`, `runtime/checkpoint/chain.go`, `runtime/checkpoint/cuts.go`, `runtime/checkpoint/inputs.go`, `runtime/checkpoint/projection.go`, `runtime/checkpoint/quiet.go`, `runtime/checkpoint/quiet_test.go`, `runtime/checkpoint/replay.go`, `runtime/checkpoint/slices.go`, `assembly/checkpoint.go`, `assembly/checkpoint_inputs.go`, `assembly/governance_checkpoint.go`, `assembly/run.go`, `assembly/task_checkpoint.go`, `assembly/unanswered_chain.go`, `golden/runtime/architecture.json`, `golden/runtime/durable_truth.json`, `golden/runtime/window_bounds.json`, `scripts/gates/race_check.sh`, `scripts/gates/test_check_runtime_workflow.py`
- `06-coherence-and-contract-sync#06.601`：`docs/EXTENSIONS.md`, `docs/OPERATION.md`, `docs/api/github_com__SpellingDragon__tagent__api__config.md`, `docs/api/github_com__SpellingDragon__tagent__api__plugin.md`, `docs/api/github_com__SpellingDragon__tagent__assembly.md`, `docs/api/github_com__SpellingDragon__tagent__examples__contract__api_plugin.md`, `docs/api/github_com__SpellingDragon__tagent__features__evolution__governance.md`, `docs/api/github_com__SpellingDragon__tagent__features__evolution__meditation.md`, `docs/api/github_com__SpellingDragon__tagent__features__rl.md`, `docs/api/github_com__SpellingDragon__tagent__memory__ledger.md`, `docs/api/github_com__SpellingDragon__tagent__memory__replay.md`, `docs/api/github_com__SpellingDragon__tagent__memory__search.md`, `docs/api/github_com__SpellingDragon__tagent__runtime__agent.md`, `docs/api/github_com__SpellingDragon__tagent__runtime__checkpoint.md`, `docs/api/github_com__SpellingDragon__tagent__runtime__compress.md`, `docs/api/github_com__SpellingDragon__tagent__runtime__delivery.md`, `docs/api/index.md`, `docs/wiki/platform/org-hot-reload.md`, `scripts/gates/product_surface_baseline.json`, `assembly/symptom_anchor_coherence_test.go`
- `06-coherence-and-contract-sync#06.602`：`assembly/prepare_test.go`, `assembly/symptom_anchor_coherence_test.go`

### 架构禁止依赖边

- 禁止依赖边 `api_config -> assembly`：配置契约层严禁反向依赖组合根
- 禁止依赖边 `api_plugin -> assembly`：插件契约层严禁反向依赖组合根
- 禁止依赖边 `memory_ledger -> assembly`：底层存储层严禁反向依赖组合根
- 禁止依赖边 `memory_search -> assembly`：检索层严禁反向依赖组合根
- 禁止依赖边 `memory_replay -> assembly`：回放投影子包严禁反向依赖组合根
- 禁止依赖边 `runtime_compress -> assembly`：下沉压缩子包严禁反向依赖组合根
- 禁止依赖边 `runtime_delivery -> assembly`：下沉交付子包严禁反向依赖组合根
- 禁止依赖边 `runtime_checkpoint -> assembly`：下沉检查点子包严禁反向依赖组合根

## D5 三级验收

- 一级直译症状锚：`go test ./assembly -run '^(TestColdBootSkipsDormantSessionWALsAndRestoresLazily|TestColdBootRecoversDirtySessionPastFrameworkCut)$' -count=1 -v`（首日红日志 `acceptance/red/C4.txt`）
- 域级规格验收：各域 `specs/*/spec.md` 场景与 `acceptance/claims.tsv` 双向闭合
- 叶级三锚验收：每叶绑定正锚、负锚与非测试消费者锚并经 `leaf done` 落账

## 约束

- [C1] (MUST, witness=test) 历史日志中间损坏零截断与流式定点读：当 某会话 history.log 中间帧发生字节翻转后通过 OpenTier 或按身份点读触及该会话历史，则 返回包装 ErrArchiveCorrupt 的错误且磁盘原始字节零截断
- [C2] (MUST, witness=test) 历史日志范围打开零读与流式定点读：当 打开已存在 history.log 的会话范围并执行单条历史事件按身份点读，则 打开阶段对 history.log 读取字节为 0，点读按帧偏移定点读取而不驻留整份文件切片
- [C3] (MUST, witness=test) 单会话读写与热索引尾扫描范围隔离：当 存在休眠及历史损坏兄弟会话时，活跃会话提交新事件并执行未答尾扫描，则 操作成功完成且对全部兄弟会话目录的热日志与历史日志读取次数均为 0
- [C4] (MUST, witness=test) 冷启动按框架切点水位惰性打开休眠会话热日志：当 多会话落盘框架检查点后冷启动且未访问静态休眠会话，或存在切点后追加的脏会话，则 静态休眠会话冷启动零打开且首次访问按需恢复，脏会话启动即恢复切点后增量
- [C5] (MUST, witness=test) 插件实例契约单轨收敛至材料声明：当 检查 plugin.Instance 方法集并经 NewFlow 装配全体插件或传入越界策略，则 Instance 仅含 Name 与 Material 且无 Port 方法，非法材料被 NewFlow 具名拒绝
- [C6] (MUST-NOT, witness=test) 严格解码具名拒绝已下线的环境块开关字段：当 使用 DecodeStrict 加载含 environment_block 的配置或检查 config.AgentSpec 字段，则 AgentSpec 不含 EnvironmentBlock 字段且 DecodeStrict 具名拒绝未知字段 environment_block
- [C7] (MUST, witness=test) 提示词与技能热变更不扰动前部历史会话前缀：当 连续执行多轮请求并在中途热修改系统提示词文件与可见技能工具集合，则 请求前部历史会话投影消息字节恒定不变，提示词与技能及插件清单统一落在末尾 RoleSystem
- [C8] (MUST, witness=test) 尾部动态段携带未结任务执行情况与插件环境注入且失败闭锁：当 运行中存在未结异步任务且挂载 EnvironmentInject 插件（正常返回与报错两种情形），则 正常时末尾 RoleSystem 同时含未结任务与插件注入块，插件报错时立即拒绝当次请求装配
- [C9] (MUST, witness=test) 向量检索支路对存活不可变事件复用纯派生内存缓存：当 对持有不可变历史事件的存储源连续发起混合检索并追加新事件，则 已缓存历史事件零重复调用 Embed，仅查询词与新事件调用嵌入且排序与全量现算一致
- [C10] (MUST, witness=test) 组合根仅保留装配接线并将领域引擎下沉至内聚子包：当 完成压缩折叠、交付义务与检查点三大子包下沉并运行真实装配与架构概念门禁，则 三大一方子包承载引擎实现，assembly 非测试代码净减不少于 5500 行且架构与概念预算门全绿
