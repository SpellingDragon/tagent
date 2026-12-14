# Design: kernel-isomorphism-and-architecture-purification

## D1 症状与修法

| 症状编号 | 用户原话 | 修法路径 | 承载叶 |
|---|---|---|---|
| S1 | assembly/run.go 仍持有约 95 个状态字段与多把锁且 runtime/{compress,delivery,checkpoint} 依赖散装闭包回调反向读写 assembly.Run；同时 memory/query 反向依赖 runtime/state 与 runtime/task，runtime/checkpoint/slices.go 反向依赖 features/evolution/governance | ADR-01: 将只读诊断投影包由 memory/query 整体迁至 runtime/query，将 runtime/checkpoint.SeatGovernanceSlice 改为窄匿名结构契约以切断两条反向依赖边，并将压缩、交付、检查点、代际发布与 RL 租约运行现场从 assembly.Run 归位至各自领域包宿主（Run 字段压至 <=35）。 | `01-unidirectional-layers-and-state-ownership#01.101`, `01-unidirectional-layers-and-state-ownership#01.102`, `01-unidirectional-layers-and-state-ownership#01.103`, `06-coherence-and-ratchet-closure#06.601`, `06-coherence-and-ratchet-closure#06.602` |
| S2 | api/plugin/phases.go 装配了 p.governors 却未在管线内消费（走 WithPolicy 旁路），DeliveryRuler 游离在 Material 端口闭表外（走 WithDeliveryRuler 旁路），observe.go 残留零消费 ObservationSource 及与 PostCommitObserver 平行重复的 ObservationSink/Observer 旁路 | ADR-02: 在 api/plugin 扩展 PortDeliveryRuling（TimingPreSideEffect + FailureFailClosed）并由 Pipeline.JudgeCall/JudgeDelivery 实际消费插件材质，物理删除 WithPolicy、WithDeliveryRuler、WithObserver 及零消费 ObservationSource/ObservationSink/Observer 旁路。 | `02-single-track-material-pipeline#02.201`, `02-single-track-material-pipeline#02.202`, `06-coherence-and-ratchet-closure#06.601`, `06-coherence-and-ratchet-closure#06.602` |
| S3 | assembly/read.go 的 tierQuerySource.QueryEvents 每次全量遍历并 JSON 解码目标分区全部事件；memory/search/store_searcher.go 单次检索双遍扫描分区且 vectors 派生缓存无容量上限与 LRU 淘汰 | ADR-03: 在 FileSegmentStore 维护随 Load/CommitFact/Withdraw 同步刷新的纯内存事件摘要索引以支持无关键字 QueryEvents 定点解码，并将 StoreSearcher 合并为单遍候选扫描、锁外调用 Embed 与 list.List+map 有界 LRU。 | `03-sublinear-query-and-bounded-search#03.301`, `03-sublinear-query-and-bounded-search#03.302`, `06-coherence-and-ratchet-closure#06.602` |
| S4 | 子 Agent 在 tool/subagent/builder.go 直接运行 trpc-agent-go/runner.NewRunner 双轨路径而未与主 Agent 的 runtime/agent 回合内核（尾部动态上下文、ToolOrder、单轨插件管线）同构；且 examples/cli-host 与 examples/wechat-bot 的 go.mod 滞留旧版未对齐主仓 v1.11.2-tagent.3 | ADR-04: 移除 tool/subagent 对 trpc-agent-go/runner.NewRunner 的直接依赖，在 assembly 内为子 Agent 构造与主 Agent 同构的 runtime/agent 回合执行器（共享尾部动态上下文、ToolOrder 与单轨插件管线），并对齐全仓 3 份 go.mod 至 v1.11.2-tagent.3。 | `04-subagent-kernel-isomorphism#04.401`, `04-subagent-kernel-isomorphism#04.402`, `06-coherence-and-ratchet-closure#06.601`, `06-coherence-and-ratchet-closure#06.602` |
| S5 | journal.go 与 session_journal.go 在建卷与原子 os.Rename 后缺少父目录 fsync 掉电持久化屏障，且 memory/ledger/rustviking_kv.go 每次读写起单键 CLI 子进程并拒绝多键原子批写；同会话在途模型流中途抢占按裁定单独立项并在边界显式登记 | ADR-05: 在 journal.go 与 session_journal.go 的全部新建文件及三处 os.Rename 后强制执行父目录 Sync() 屏障并具名上浮错误，物理移除非原子单键子进程桥 rustviking_kv.go 及 StorageFile 配置项，同步耐久定位文档与部署向导。 | `05-honest-durable-storage#05.501`, `05-honest-durable-storage#05.502`, `06-coherence-and-ratchet-closure#06.601`, `06-coherence-and-ratchet-closure#06.602` |

## ADR 架构决策记录

### ADR-01：单向分层闭锁与组合根领域状态主权归位（高风险）

- **决策**：将只读诊断投影包由 memory/query 整体迁至 runtime/query，将 runtime/checkpoint.SeatGovernanceSlice 改为窄匿名结构契约以切断两条反向依赖边，并将压缩、交付、检查点、代际发布与 RL 租约运行现场从 assembly.Run 归位至各自领域包宿主（Run 字段压至 <=35）。
- **否决备选方案**：在 assembly 内拆分子结构体但仍保留散装闭包回调注入 runtime 子包（否决理由：仅做物理文件挪移而未归位状态所有权，回调环与隐式锁序风险依旧存在）
- **权衡**：一次性改动跨包导入面与子系统构造签名较广，但彻底消除散装闭包回调群与上帝结构体锁耦合，无需新增未绑定导出概念。
- **承载叶**：`01-unidirectional-layers-and-state-ownership#01.101`, `01-unidirectional-layers-and-state-ownership#01.102`, `01-unidirectional-layers-and-state-ownership#01.103`

### ADR-02：治理、交付裁决与事后观测收敛至单一 Material 插件管线（高风险）

- **决策**：在 api/plugin 扩展 PortDeliveryRuling（TimingPreSideEffect + FailureFailClosed）并由 Pipeline.JudgeCall/JudgeDelivery 实际消费插件材质，物理删除 WithPolicy、WithDeliveryRuler、WithObserver 及零消费 ObservationSource/ObservationSink/Observer 旁路。
- **否决备选方案**：保留 WithPolicy/WithDeliveryRuler 作为兼容包装器在内部转调 WithPlugins（否决理由：违反零兼容垫片纪律且无法压降公开产品面与导出接口棘轮预算）
- **权衡**：破坏性移除旧宿主装配选项与平行观测接口，所有调用点与契约范例须同步迁移至 WithPlugins，但根治双轨绕过与悬置切片隐患。
- **承载叶**：`02-single-track-material-pipeline#02.201`, `02-single-track-material-pipeline#02.202`

### ADR-03：FileSegmentStore 内存派生摘要索引下推与 StoreSearcher 单遍有界 LRU（常规）

- **决策**：在 FileSegmentStore 维护随 Load/CommitFact/Withdraw 同步刷新的纯内存事件摘要索引以支持无关键字 QueryEvents 定点解码，并将 StoreSearcher 合并为单遍候选扫描、锁外调用 Embed 与 list.List+map 有界 LRU。
- **否决备选方案**：将事件摘要与候选嵌入向量落盘为独立二级索引文件（否决理由：引入跨崩溃双写一致性负担与第二持久化真相风险）
- **权衡**：每个存活事件在内存保留轻量定长元数据摘要，换取历史分页查询 O(Limit) 解码复杂度与向量缓存严格有界零持久化第二真相。
- **承载叶**：`03-sublinear-query-and-bounded-search#03.301`, `03-sublinear-query-and-bounded-search#03.302`

### ADR-04：拔除子 Agent tRPC Runner 双轨并复用 runtime/agent 同构回合内核（高风险）

- **决策**：移除 tool/subagent 对 trpc-agent-go/runner.NewRunner 的直接依赖，在 assembly 内为子 Agent 构造与主 Agent 同构的 runtime/agent 回合执行器（共享尾部动态上下文、ToolOrder 与单轨插件管线），并对齐全仓 3 份 go.mod 至 v1.11.2-tagent.3。
- **否决备选方案**：在 trpc runner 外层叠加适配器模拟主 Agent 插件回调（否决理由：保留双引擎维护成本且无法保证回合尾帧与治理语义逐字节同构）
- **权衡**：需在 runtime/agent 暴露干净的子回合上下文装配与执行委托面，但彻底消除主子回合在策略拦截、动态尾部环境与工具排序上的语义分裂。
- **承载叶**：`04-subagent-kernel-isomorphism#04.401`, `04-subagent-kernel-isomorphism#04.402`

### ADR-05：持久日志父目录 fsync 掉电屏障与物理移除单键 CLI 版 rustviking_kv（高风险）

- **决策**：在 journal.go 与 session_journal.go 的全部新建文件及三处 os.Rename 后强制执行父目录 Sync() 屏障并具名上浮错误，物理移除非原子单键子进程桥 rustviking_kv.go 及 StorageFile 配置项，同步耐久定位文档与部署向导。
- **否决备选方案**：增加可选 memory.fsync 配置开关控制目录同步并保留 rustviking_kv 作降级后端（否决理由：违背诚实持久底座契约，保留非原子单键 CLI 后端会继续破坏多键批写事务不变量）
- **权衡**：建卷与切卷 Rename 增加一次目录级 fsync 系统调用开销，但闭合崩溃掉电目录项丢失窗口并使所有在册持久后端均诚实兑现 AtomicBatch=true。
- **承载叶**：`05-honest-durable-storage#05.501`, `05-honest-durable-storage#05.502`

## 架构组件端口与状态主权增量

- **strict_edges**：关闭

### 模块与端口增量

| 模块 (Op) | 路径前缀 | 端口 (Op / Breaking) | 签名 | 公开符号 | 承载叶 |
|---|---|---|---|---|---|
| `api_config` (`keep`) | `api/config` | `ConfigSpec` (`keep`, compat) | type AgentSpec struct | `AgentSpec`, `AgentSpecs` | - |
| `api_durable` (`keep`) | `api/durable` | `DurableScope` (`keep`, compat) | type Scope struct | `Scope`, `Session`, `Framework` | - |
| `api_event` (`keep`) | `api/event` | `EventModel` (`keep`, compat) | type Address struct | `Address`, `AgentID`, `Checkpoint` | - |
| `api_plugin` (`~ modify`) | `api/plugin` | `SingleTrackMaterial` (`~ modify`, BREAKING) | NewFlow(instances ...Instance) (*Pipeline, error) | `NewFlow`, `Pipeline`, `Instance`, `PortDeliveryRuling`, `JudgeCall`, `JudgeDelivery` | `02-single-track-material-pipeline#02.201`, `02-single-track-material-pipeline#02.202` |
| `memory_ledger` (`~ modify`) | `memory/ledger` | `HonestTierOpen` (`~ modify`, BREAKING) | OpenTier(ctx context.Context, cfg StorageConfig) (Tier, error) | `OpenTier`, `OpenAtomicStore`, `StorageJournal`, `StorageLocalFile`, `ErrJournalBarrier` | `05-honest-durable-storage#05.501`, `05-honest-durable-storage#05.502` |
| `memory_ledger` (`~ modify`) | `memory/ledger` | `SegmentStoreIndex` (`~ modify`, compat) | CommitFact / FileSegmentStore | `CommitFact`, `AtomicStore` | `03-sublinear-query-and-bounded-search#03.302` |
| `memory_search` (`~ modify`) | `memory/search` | `BoundedStoreSearcher` (`~ modify`, compat) | NewStoreSearcher(source ReferenceSource, embedder memory.Embedder) *StoreSearcher | `NewStoreSearcher`, `StoreSearcher`, `Search` | `03-sublinear-query-and-bounded-search#03.301` |
| `memory_replay` (`keep`) | `memory/replay` | `ReplayFold` (`keep`, compat) | ApplyProducts / AgeFoldPlan | `AgeFoldPlan`, `ApplyProducts` | - |
| `runtime_state` (`~ modify`) | `runtime/state` | `StateAndGenerationHost` (`~ modify`, compat) | AgentBinding / Adopt | `AgentBinding`, `Adopt` | `01-unidirectional-layers-and-state-ownership#01.103` |
| `runtime_task` (`keep`) | `runtime/task` | `TaskAccount` (`keep`, compat) | Admit / Accepted | `Admit`, `Accepted` | - |
| `runtime_query` (`+ add`) | `runtime/query` | `DiagnosticProjection` (`+ add`, BREAKING) | NewProjection / ListFilter | `NewProjection`, `ListFilter`, `AuthorizationScope` | `01-unidirectional-layers-and-state-ownership#01.101` |
| `runtime_compress` (`~ modify`) | `runtime/compress` | `CompressSubsystem` (`~ modify`, compat) | FoldWindow / ExecutePending | `FoldWindow`, `ExecutePending` | `01-unidirectional-layers-and-state-ownership#01.102` |
| `runtime_delivery` (`~ modify`) | `runtime/delivery` | `DeliverySubsystem` (`~ modify`, BREAKING) | ApproveHeld / AcceptTarget | `ApproveHeld`, `AcceptTarget` | `02-single-track-material-pipeline#02.202`, `01-unidirectional-layers-and-state-ownership#01.102` |
| `runtime_checkpoint` (`~ modify`) | `runtime/checkpoint` | `CheckpointAndGovernanceSeat` (`~ modify`, BREAKING) | SeatGovernanceSlice / AwaitSession | `SeatGovernanceSlice`, `AwaitSession` | `01-unidirectional-layers-and-state-ownership#01.101`, `01-unidirectional-layers-and-state-ownership#01.102` |
| `runtime_agent` (`~ modify`) | `runtime/agent` | `IsomorphicTurnEngine` (`~ modify`, compat) | Agent / Begin | `Agent`, `Begin` | `04-subagent-kernel-isomorphism#04.401` |
| `tool_subagent` (`~ modify`) | `tool/subagent` | `SubagentBind` (`~ modify`, BREAKING) | Bind / Builder | `Bind`, `Builder` | `04-subagent-kernel-isomorphism#04.402` |
| `features_governance` (`~ modify`) | `features/evolution/governance` | `GovernancePluginInstance` (`~ modify`, compat) | Policy.Material() plugin.Material | `Bind`, `Admit` | `02-single-track-material-pipeline#02.201` |
| `features_telemetry` (`~ modify`) | `features/telemetry` | `TelemetryPluginInstance` (`~ modify`, BREAKING) | NewCommitObserver / NewLogObserver | `NewCommitObserver`, `NewLogObserver` | `02-single-track-material-pipeline#02.202` |
| `features_rl` (`~ modify`) | `features/rl` | `RLLeaseHost` (`~ modify`, compat) | Accept / Admitted | `Accept`, `Admitted` | `01-unidirectional-layers-and-state-ownership#01.103` |
| `assembly` (`~ modify`) | `assembly` | `PublicBootAndQuery` (`~ modify`, BREAKING) | Boot / Assemble / WithPlugins / QueryEvents | `Boot`, `Assemble`, `WithPlugins`, `QueryEvents` | `02-single-track-material-pipeline#02.202`, `03-sublinear-query-and-bounded-search#03.302`, `01-unidirectional-layers-and-state-ownership#01.102`, `01-unidirectional-layers-and-state-ownership#01.103`, `06-coherence-and-ratchet-closure#06.601`, `06-coherence-and-ratchet-closure#06.602` |

### 依赖边增量

| 依赖边 | Op | 契约 | 理由 | 承载叶 |
|---|---|---|---|---|
| `memory_query -> runtime_state` | `- remove` | `旧逆向依赖边` | 切断 memory/* -> runtime/* 反向依赖并物理迁出 memory/query | `01-unidirectional-layers-and-state-ownership#01.101` |
| `memory_query -> runtime_task` | `- remove` | `旧逆向依赖边` | 切断 memory/* -> runtime/* 反向依赖并物理迁出 memory/query | `01-unidirectional-layers-and-state-ownership#01.101` |
| `runtime_checkpoint -> features_governance` | `- remove` | `旧逆向依赖边` | SeatGovernanceSlice 改用窄匿名结构契约切断 runtime/* -> features/* 反向依赖 | `01-unidirectional-layers-and-state-ownership#01.101` |
| `runtime_query -> runtime_state` | `+ add` | `NewProjection 只读状态视图` | 运行时诊断投影只读读取会话与代际状态 | `01-unidirectional-layers-and-state-ownership#01.101` |
| `runtime_query -> runtime_task` | `+ add` | `NewProjection 只读任务视图` | 运行时诊断投影只读读取任务与通知义务 | `01-unidirectional-layers-and-state-ownership#01.101` |
| `assembly -> runtime_query` | `+ add` | `Run.Query 诊断投影委托` | 薄组合根暴露只读运行时诊断投影 | `01-unidirectional-layers-and-state-ownership#01.101` |
| `assembly -> api_plugin` | `~ modify` | `NewFlow / WithPlugins 单轨管线` | 薄组合根挂载单一 Material 插件管线并拔除旁路选项 | `02-single-track-material-pipeline#02.201`, `02-single-track-material-pipeline#02.202` |
| `features_governance -> api_plugin` | `~ modify` | `Instance(PortCallRuling)` | 风险治理策略直接实现单一 Material 插件接口 | `02-single-track-material-pipeline#02.201` |
| `runtime_delivery -> api_plugin` | `~ modify` | `Pipeline.JudgeDelivery(PortDeliveryRuling)` | 交付子系统经单轨管线执行交付前裁决 | `02-single-track-material-pipeline#02.202` |
| `assembly -> memory_ledger` | `~ modify` | `OpenTier & FileSegmentStore 摘要索引下推` | 薄组合根打开带目录 fsync 屏障的持久存储并下推无关键字 QueryEvents | `05-honest-durable-storage#05.501`, `03-sublinear-query-and-bounded-search#03.302` |
| `assembly -> memory_search` | `~ modify` | `NewStoreSearcher 有界 LRU 混合检索` | 薄组合根装配单遍扫描与有界 LRU 混合检索器 | `03-sublinear-query-and-bounded-search#03.301` |
| `tool_subagent -> runtime_agent` | `~ modify` | `Bind 同构回合执行委托` | 子 Agent 拔除 tRPC Runner 双轨并复用 runtime/agent 回合内核 | `04-subagent-kernel-isomorphism#04.401`, `04-subagent-kernel-isomorphism#04.402` |
| `assembly -> runtime_compress` | `~ modify` | `压缩领域宿主自持运行态` | 组合根委托自持窗口与队列状态的压缩子系统 | `01-unidirectional-layers-and-state-ownership#01.102` |
| `assembly -> runtime_delivery` | `~ modify` | `交付领域宿主自持运行态` | 组合根委托自持挂起交付账与重试循环的交付子系统 | `01-unidirectional-layers-and-state-ownership#01.102` |
| `assembly -> runtime_checkpoint` | `~ modify` | `检查点领域宿主自持运行态` | 组合根委托自持休眠范围与唤醒栅栏的检查点子系统 | `01-unidirectional-layers-and-state-ownership#01.102` |
| `assembly -> runtime_state` | `~ modify` | `GenerationRegistry 代际发布宿主` | 代际热重载发布面下沉至 runtime/state 持有 | `01-unidirectional-layers-and-state-ownership#01.103` |
| `assembly -> features_rl` | `~ modify` | `RL 租约与轨迹采样领域宿主` | RL 租约与采样现场下沉至 features/rl 持有 | `01-unidirectional-layers-and-state-ownership#01.103` |

### 状态主权表（Authority / Projection）

| 状态ID | 类型 | Op | 载体 | 承载模块 | derived_from | invalidated_by | rebuilt_by | 承载叶 |
|---|---|---|---|---|---|---|---|---|
| `durable_fact_journal` | `authority` | `~ modify` | `memory/ledger/{journal.go,session_journal.go} (CRC32C 追加帧日志 + 父目录 fsync)` | `memory_ledger` | - | Commit / CommitFact 原子追加帧与会话 WAL 切卷 Rename+DirSync | OpenTier / OpenAtomicStore 冷启动或恢复期逐帧 CRC32C 校验回放 | `05-honest-durable-storage#05.501`, `05-honest-durable-storage#05.502` |
| `subsystem_runtime_state` | `authority` | `~ modify` | `runtime/{compress,delivery,checkpoint} 领域宿主私有运行现场与互斥锁` | `runtime_checkpoint` | - | 回合提交、压缩折叠触发、交付结算与会话休眠/唤醒状态转移 | Assemble 启动或惰性唤醒时从持久事实链与检查点切片折叠恢复 | `01-unidirectional-layers-and-state-ownership#01.102` |
| `generation_and_rl_lease_state` | `authority` | `~ modify` | `runtime/state 代际发布注册表与 features/rl 租约采样账本` | `runtime_state` | - | 合法配置 Reload 原子切换发布代或 RL 租约认领/释放 | Boot/Assemble 初始化首代发布面并在非法重载时保持在役代不变 | `01-unidirectional-layers-and-state-ownership#01.103` |
| `boundedVectorLRU` | `projection` | `~ modify` | `memory/search.StoreSearcher.vectors (list.List + map 有界 LRU, 默认上限 1024)` | `memory_search` | 存活不可变事件的原文引用与文本 SHA-256 摘要及容量上限预算 | Search 检测到事件撤回 (!Reference) 或文本 SHA-256 摘要失配及超出容量上限 LRU 淘汰 | Search 在锁外按需调用 embedder.Embed 重新计算并写回有界 LRU | `03-sublinear-query-and-bounded-search#03.301` |
| `eventSummaryIndex` | `projection` | `+ add` | `memory/ledger.FileSegmentStore 内存分区事件轻量摘要索引` | `memory_ledger` | KV/journal 持久存储中各分区已提交未撤回事件的原文记录 | CommitFact 提交新事件或撤回标记写入时同步增量更新/剔除内存摘要项 | Load 打开或重开分区存储时从持久段记录全量扫描构建内存摘要索引 | `03-sublinear-query-and-bounded-search#03.302` |
| `runtime_diagnostic_projection` | `projection` | `+ add` | `runtime/query.Projection 授权过滤只读诊断快照` | `runtime_query` | runtime/state 会话代际状态与 runtime/task 任务审批通知账本 | 会话状态推进、任务准入结算或注意力投影变更后按查询实时读取最新状态 | NewProjection 绑定只读源并在 Query/Read 调用时按 AuthorizationScope 实时组装快照 | `01-unidirectional-layers-and-state-ownership#01.101` |

## 核心逻辑增量（时序分叉与状态机异常三态）

#### 时序分叉 SEQ-01：插件治理、交付裁决与事后观测单轨 Material 分派

- **参与者**：assembly、api_plugin、features_governance、runtime_delivery、features_telemetry | **等价性**：`合法治理放行/拦截、交付前 FailClosed 裁决与提交后审计观测的业务判定结果同构且零旁路逃逸` | **承载叶**：`02-single-track-material-pipeline#02.201`, `02-single-track-material-pipeline#02.202`
- **共享前置（shared_prefix）**：`assembly -> api_plugin`: 启动期收集插件实例准备构建运行管线
- **分叉点（divergence_point）**：插件能力注册与运行期裁决/观测分派入口

| 维度 | 变更前（Before） | 变更后（After） |
|---|---|---|
| 守卫条件 | 存在 WithPolicy / WithDeliveryRuler / WithObserver 宿主旁路选项且 Pipeline 悬置 p.governors | 唯一经 WithPlugins 注入 Instance.Material() 七端口闭表并由 NewFlow 校验策略合法性 |
| 控制流分支 | `assembly -> features_governance`: 经 WithPolicy/declaredGovernorOf 旁路直绑调用策略，绕过 Pipeline.governors；`assembly -> runtime_delivery`: 经 WithDeliveryRuler 旁路注入交付裁决器，并存重复 ObservationSink/Observer | `api_plugin -> features_governance`: Pipeline.JudgeCall 按声明顺序分派 PortCallRuling 实例；`runtime_delivery -> api_plugin`: Pipeline.JudgeDelivery 按 TimingPreSideEffect + FailureFailClosed 分派 PortDeliveryRuling；`api_plugin -> features_telemetry`: 回合提交后统一经 PortPostCommitObserve 分派观测实例 |

- **共享收尾（shared_suffix）**：`api_plugin -> assembly`: 向回合内核返回确定性裁决结果并记录事后观测

#### 时序分叉 SEQ-02：亚线性历史查询下推与混合检索单遍锁外嵌入

- **参与者**：assembly、memory_search、memory_ledger | **等价性**：`相同授权分区与查询条件下的排序分页引用结果及已撤回事件不可见性保持严格一致` | **承载叶**：`03-sublinear-query-and-bounded-search#03.301`, `03-sublinear-query-and-bounded-search#03.302`
- **共享前置（shared_prefix）**：`memory_search -> assembly`: 携带授权分区集、时间/类型过滤条件发起检索或历史事件读取
- **分叉点（divergence_point）**：候选事件过滤解码路径与混合检索扫描/向量缓存管理

| 维度 | 变更前（Before） | 变更后（After） |
|---|---|---|
| 守卫条件 | QueryEvents 全量遍历并 JSON 解码分区内全部事件；StoreSearcher 分两次扫描分区且无界 map 缓存向量 | 无关键字 QueryEvents 命中内存摘要索引仅解码 Limit 窗口；StoreSearcher 单遍扫描、锁外 Embed 并写入有界 LRU |
| 控制流分支 | `assembly -> memory_ledger`: 读取目标分区全量原始事件字节并逐条 JSON 反序列化后在内存裁剪；`memory_search -> assembly`: keywordLeg 与 vectorLeg 分别调用 QueryEvents 双遍扫描，向量永久驻留无界 map | `assembly -> memory_ledger`: FileSegmentStore 先在内存派生摘要索引过滤类型/时间窗口并裁剪 Limit，仅定点解码命中事件；`memory_search -> memory_search`: searchSinglePass 单遍构建双腿候选、在 s.mu 锁外执行 Embed 并经 boundedVectorLRU 淘汰旧项 |

- **共享收尾（shared_suffix）**：`memory_search -> assembly`: 经 RRF 融合与游标签名校验返回当前页原文引用

#### 时序分叉 SEQ-03：子 Agent 拔除 tRPC Runner 双轨并复用同构 runtime/agent 回合内核

- **参与者**：assembly、tool_subagent、runtime_agent、api_plugin | **等价性**：`子 Agent 的会话委派、多轮续跑与结果回传契约不变，且完整获得主内核尾部动态环境、ToolOrder 与单轨 Material 治理` | **承载叶**：`04-subagent-kernel-isomorphism#04.401`, `04-subagent-kernel-isomorphism#04.402`
- **共享前置（shared_prefix）**：`runtime_agent -> tool_subagent`: 父回合发起 subagent 委派或带续跑标识的工具调用
- **分叉点（divergence_point）**：子 Agent 回合引擎实例化与请求上下文/插件管线驱动方式

| 维度 | 变更前（Before） | 变更后（After） |
|---|---|---|
| 守卫条件 | tool/subagent/builder.go 直接调用 trpc-agent-go/runner.NewRunner 执行独立双轨回合循环 | assembly 为子 Agent 装配与主 Agent 同构的 runtime/agent 回合内核并经 tool/subagent.Bind 声明式绑定 |
| 控制流分支 | `tool_subagent -> tool_subagent`: 内部调用 trpc runner.NewRunner，缺失主内核尾部动态上下文与单轨插件裁决 | `tool_subagent -> assembly`: 经 Bind 绑定的同构委派接口请求子会话回合执行；`assembly -> runtime_agent`: 复用 runtime/agent 同一回合引擎、尾部动态请求装配与 api/plugin 单轨管线 |

- **共享收尾（shared_suffix）**：`tool_subagent -> runtime_agent`: 将子回合结构化结果与状态事件写回父任务链

#### 状态机 SM-01：持久日志多键原子批写与建卷/Rename 父目录 fsync 状态机

- **状态集**：`OpenReady`, `FrameSynced`, `RenamedAndDirSynced`, `BarrierFailed`
- **不变量**：
  - 所有在册持久后端（journal / localfile）必须同时满足 Durable=true 与 AtomicBatch=true，已移除的 file/rustviking 后端在 OpenTier 阶段具名拒绝
  - 任何新建日志/历史/索引文件及 os.Rename 原子替换在返回成功前必须完成文件 Sync() 与父目录 Sync()

| 转移 | 状态迁移 | 事件 / 守卫 / 动作 | 异常后置 disk | 异常后置 memory | 异常后置 retry | 承载叶 |
|---|---|---|---|---|---|---|
| `T1_BatchCommit` (`~ modify`) | `OpenReady -> FrameSynced` | `Commit(Batch{Puts, Deletes}) 多键原子批写` / 持有存储根独占写锁且后端属于在册持久引擎 / 编码带长度头与 CRC32C 的单帧追加写入日志文件并执行文件 Sync()（新建卷时连带父目录 Sync()） | 未通过完整帧刷盘的尾残段在重开时按 CRC32C 边界安全截断，已提交旧帧零损毁 | 返回 ErrJournalBarrier 或 ErrCommitUncertain，内存槽表与摘要索引不发布未确认批次 | 底层 I/O 恢复后重开或按幂等批次键重试可一致恢复写序 | `05-honest-durable-storage#05.501`, `05-honest-durable-storage#05.502` |
| `T2_SwitchAndRename` (`~ modify`) | `FrameSynced -> RenamedAndDirSynced` | `索引快照落盘或检查点触发会话 WAL 切卷 os.Rename` / 临时文件已写完并完成文件级 Sync() / 执行 os.Rename 原子替换目标文件并立即对所在父目录执行 Sync() 持久化目录项 | 父目录 Sync() 失败时临时或替换状态不静默视作持久完成，重开由 CRC32C 日志真源校验兜底 | 具名上浮目录同步错误（封装 ErrJournalBarrier），拒绝静默吞没 | 重新打开存储根后从完整日志帧重建派生索引并恢复切卷服务 | `05-honest-durable-storage#05.501`, `05-honest-durable-storage#05.502` |
| `T3_RefuseRemovedBackend` (`~ modify`) | `OpenReady -> BarrierFailed` | `OpenTier / OpenAtomicStore 传入已移除的 file 或 rustviking 后端类型` / cfg.Type 不属于 journal / localfile / memory 闭表 / 拒绝启动外部单键 CLI 子进程并立即返回 ErrUnknownTier | 不创建目录、锁文件或任何半成品存储结构 | 不分配或泄漏任何打开句柄与后台协程 | 调用方改为 journal 或 localfile 后再次 OpenTier 正常成功 | `05-honest-durable-storage#05.501`, `05-honest-durable-storage#05.502` |

#### 状态机 SM-02：薄组合根启动、领域宿主状态恢复与代际热重载状态机

- **状态集**：`Assembling`, `ActiveGeneration`, `ReloadValidating`, `Closing`
- **不变量**：
  - assembly.Run 结构体字段总数不超过 35，压缩、交付、检查点、代际发布与 RL 租约可变状态由各自领域宿主封闭持有
  - 全仓满足 api/* -> memory/* -> runtime/* -> features/* -> assembly -> cli 严格单向无回边

| 转移 | 状态迁移 | 事件 / 守卫 / 动作 | 异常后置 disk | 异常后置 memory | 异常后置 retry | 承载叶 |
|---|---|---|---|---|---|---|
| `T1_BootAndRestore` (`~ modify`) | `Assembling -> ActiveGeneration` | `Boot / Assemble 打开存储、挂载单轨 Material 管线并恢复各领域宿主切片` / 插件 Material 策略合法、治理座绑定通过且持久切点/日志帧未损坏 / 初始化自持状态的 compress/delivery/checkpoint/state/rl 宿主与同构 subagent 绑定，发布首代运行实例 | 恢复或装配校验失败时零改写磁盘热 WAL 与历史日志，立即释放根写锁 | 不发布半初始化 Run 句柄，不泄漏会话槽或重试协程 | 修复非法插件声明或配置后再次 Boot 幂等成功 | `01-unidirectional-layers-and-state-ownership#01.101`, `01-unidirectional-layers-and-state-ownership#01.102`, `06-coherence-and-ratchet-closure#06.601`, `06-coherence-and-ratchet-closure#06.602` |
| `T2_AtomicGenerationReload` (`~ modify`) | `ActiveGeneration -> ReloadValidating` | `Reload 提交新一代配置声明` / 实例未进入 Closing 且新配置通过严格模式与插件管线校验 / 在 runtime/state 代际宿主内构建候选发布代并原子切换当前发布面，旧代平稳排空 | 非法重载在校验期拒绝，不向持久事实链写入伪造 config_change 事件 | 丢弃候选代构建中间态，在役 GenerationRegistry 发布面与 RL 租约表保持原状 | 提交修正后的合法配置可再次触发 Reload 并正常切换 | `01-unidirectional-layers-and-state-ownership#01.103` |

## D2 域表

| 域 | 职责 | 依赖 | 被依赖方 | 接口面 | 禁止 |
|---|---|---|---|---|---|
| 01-unidirectional-layers-and-state-ownership | 切断 runtime/checkpoint->features 与 memory/query->runtime 两条反向依赖并将压缩、交付、检查点、代际重载与 RL 租约运行现场从 assembly.Run 归位至各自领域宿主，压降 assembly.Run 至 <=35 字段 | 无 | 02-single-track-material-pipeline、03-sublinear-query-and-bounded-search、04-subagent-kernel-isomorphism、05-honest-durable-storage、06-coherence-and-ratchet-closure | runtime/checkpoint.SeatGovernanceSlice / runtime/query.NewProjection / assembly.Assemble | 禁止 memory/* 导入 runtime/*、禁止 runtime/* 导入 features/*、禁止向压缩/交付/检查点子系统继续传散装闭包回调群、禁止突破 new_max<=59 |
| 02-single-track-material-pipeline | 在 api/plugin.Pipeline 内激活 p.governors 消费并纳入 PortDeliveryRuling，令治理、交付裁决与遥测观测全量走 Instance.Material() 单轨管线，物理删除 WithPolicy/WithDeliveryRuler/WithObserver 及 ObservationSource/ObservationSink/Observer 旁路 | 01-unidirectional-layers-and-state-ownership#01.101 | 04-subagent-kernel-isomorphism、06-coherence-and-ratchet-closure | api/plugin.NewFlow / Pipeline.JudgeCall / Pipeline.JudgeDelivery / assembly.WithPlugins | 禁止保留已退役旁路选项或兼容垫片、禁止新增游离于 Material 端口闭表之外的插件钩子、禁止遗漏契约范例与红线注释同步 |
| 03-sublinear-query-and-bounded-search | 将 StoreSearcher 改为单遍扫描、锁外嵌入与有界 LRU 淘汰，并在 FileSegmentStore 建立纯内存派生摘要索引使 QueryEvents 下推过滤仅定点解码命中载荷 | 01-unidirectional-layers-and-state-ownership#01.101、05-honest-durable-storage#05.501 | 06-coherence-and-ratchet-closure | memory/search.NewStoreSearcher / StoreSearcher.Search / assembly.QueryEvents | 禁止持久化第二真相索引文件、禁止在存储锁或 s.mu 内同步调用 embedder.Embed、禁止跨授权分区泄漏缓存向量或索引记录 |
| 04-subagent-kernel-isomorphism | 对齐 examples/cli-host 与 examples/wechat-bot 的 go.mod 至 v1.11.2-tagent.3，并拔除 tool/subagent 的 trpc runner 双轨使子 Agent 首次委派与续跑全量经 runtime/agent 同构内核执行 | 01-unidirectional-layers-and-state-ownership#01.101、02-single-track-material-pipeline#02.202 | 06-coherence-and-ratchet-closure | tool/subagent.Builder.Bind / tool/subagent.New / runtime/agent.Consumer | 禁止在生产包保留 trpc-agent-go/runner 导入、禁止保留 Builder.Build/Serve 兼容开关、禁止子模块 go.mod 与根模块 trpc-agent-go 版本不一致 |
| 05-honest-durable-storage | 在持久日志与会话日志的新建卷及原子替换路径补齐父目录 fsync 掉电持久化屏障，并物理移除单键 CLI 子进程版 rustviking_kv 及其残留引用 | 01-unidirectional-layers-and-state-ownership#01.101 | 03-sublinear-query-and-bounded-search、06-coherence-and-ratchet-closure | memory/ledger.OpenTier / memory/ledger.AtomicStore | 禁止复活已下线的顶层 memory.fsync 外部 YAML 键、禁止保留单键非原子的 CLI 子进程存储后端、禁止静默吞没父目录 Sync 错误 |
| 06-coherence-and-ratchet-closure | 实质下调导出接口概念棘轮上限与测试钩子基线、刷新 Godoc 快照与权威文档，并在公共 assembly.Boot 入口完成五大纯化域联合回归及全仓门禁验收 | 01-unidirectional-layers-and-state-ownership、02-single-track-material-pipeline、03-sublinear-query-and-bounded-search、04-subagent-kernel-isomorphism、05-honest-durable-storage | 无 | assembly.Boot / scripts/lint.sh | 禁止上调 new_max 或 exported_interfaces_max、禁止保留 stale 豁免行、禁止在权威文档残留已删除旁路接口或旧包路径 |

## D3 波次表

| 波次 | 工作项 | 并发与合单依据 | 解锁前置 |
|---|---|---|---|
| W1 | 01-unidirectional-layers-and-state-ownership#01.101 | 拓扑波次自动推导与触碰集合单 | S5 主动审阅 --ack 签字与首日红在档 |
| W2 | 02-single-track-material-pipeline#02.201 ∥ 05-honest-durable-storage#05.501 | 拓扑波次自动推导与触碰集合单 | W1 前置叶完成落账 |
| W3 | 03-sublinear-query-and-bounded-search#03.301 ∥ 05-honest-durable-storage#05.502 | 拓扑波次自动推导与触碰集合单 | W2 前置叶完成落账 |
| W4 | 03-sublinear-query-and-bounded-search#03.302 | 拓扑波次自动推导与触碰集合单 | W3 前置叶完成落账 |
| W5 | 02-single-track-material-pipeline#02.202 | 拓扑波次自动推导与触碰集合单 | W4 前置叶完成落账 |
| W6 | 04-subagent-kernel-isomorphism#04.401 | 拓扑波次自动推导与触碰集合单 | W5 前置叶完成落账 |
| W7 | 04-subagent-kernel-isomorphism#04.402 | 拓扑波次自动推导与触碰集合单 | W6 前置叶完成落账 |
| W8 | 01-unidirectional-layers-and-state-ownership#01.102 | 拓扑波次自动推导与触碰集合单 | W7 前置叶完成落账 |
| W9 | 01-unidirectional-layers-and-state-ownership#01.103 | 拓扑波次自动推导与触碰集合单 | W8 前置叶完成落账 |
| W10 | 06-coherence-and-ratchet-closure#06.601 | 拓扑波次自动推导与触碰集合单 | W9 前置叶完成落账 |
| W11 | 06-coherence-and-ratchet-closure#06.602 | 拓扑波次自动推导与触碰集合单 | W10 前置叶完成落账 |

## D4 合并规则

### 叶级精确写面

- `01-unidirectional-layers-and-state-ownership#01.101`：`assembly/governance_checkpoint.go`, `assembly/host_attention.go`, `assembly/host_attention_test.go`, `assembly/host_diagnostics.go`, `assembly/read.go`, `assembly/run.go`, `assembly/skeleton_assert.go`, `cli/cli.go`, `cli/skeleton_assert.go`, `examples/contract/memory_query/Assembly_example.go`, `examples/contract/memory_query/AttentionReading_example.go`, `examples/contract/memory_query/DetailSource_example.go`, `examples/contract/memory_query/Detail_blocked_example.go`, `examples/contract/memory_query/Detail_refusal_example.go`, `examples/contract/memory_query/ReadingSource_example.go`, `examples/contract/memory_query/Reading_example.go`, `examples/contract/memory_query/doc.go`, `examples/contract/runtime_query/Assembly_example.go`, `examples/contract/runtime_query/AttentionReading_example.go`, `examples/contract/runtime_query/DetailSource_example.go`, `examples/contract/runtime_query/Detail_blocked_example.go`, `examples/contract/runtime_query/Detail_refusal_example.go`, `examples/contract/runtime_query/ReadingSource_example.go`, `examples/contract/runtime_query/Reading_example.go`, `examples/contract/runtime_query/doc.go`, `golden/runtime/architecture.json`, `memory/query/attention.go`, `memory/query/cursor.go`, `memory/query/inventory.go`, `memory/query/inventory_test.go`, `memory/query/reading.go`, `memory/query/skeleton_assert.go`, `memory/query/snapshot.go`, `memory/query/snapshot_test.go`, `memory/query/subscribe.go`, `memory/query/types.go`, `runtime/checkpoint/slices.go`, `runtime/checkpoint/unidirectional_layers_anchor_test.go`, `runtime/query/attention.go`, `runtime/query/cursor.go`, `runtime/query/inventory.go`, `runtime/query/inventory_test.go`, `runtime/query/reading.go`, `runtime/query/skeleton_assert.go`, `runtime/query/snapshot.go`, `runtime/query/snapshot_test.go`, `runtime/query/subscribe.go`, `runtime/query/types.go`, `scripts/gates/check_concept_budget.py`, `scripts/gates/test_check_runtime_architecture.py`, `tests/integration/acceptance/scenario_s08_test.go`, `tests/integration/capabilities/critical_calls_hold_through_formal_path_test.go`, `tests/integration/capabilities/event_integrity_test.go`, `tests/integration/capabilities/formal_loop_enforces_policy_test.go`, `tests/integration/capabilities/formal_wrapper_admission_test.go`, `tests/integration/execution/event_integrity_test.go`, `tests/integration/execution/new_tool_adapter_test.go`, `tests/integration/execution/receipt_background_separation_test.go`, `tests/integration/execution/response_call_cap_fuse_test.go`, `tests/integration/history/event_integrity_test.go`, `tests/integration/history/restore_refuses_chain_without_spec_test.go`, `tests/integration/host/attention_lifecycle_test.go`, `tests/integration/host/attention_projection_test.go`, `tests/integration/host/close_refuses_while_model_in_flight_test.go`, `tests/integration/host/diagnostic_endpoint_requires_authentication_test.go`, `tests/integration/host/file_fact_test.go`, `tests/integration/host/formal_publish_refuses_missing_evidence_test.go`, `tests/integration/host/public_runtime_entry_test.go`, `tests/integration/host/query_shows_published_agent_state_test.go`, `tests/integration/host/reentry_no_retroactive_denial_test.go`, `tests/integration/host/runtime_visibility_test.go`, `tests/integration/host/soak_continuity_test.go`, `tests/integration/inspection/attention_inventory_test.go`, `tests/integration/inspection/consumer_protocol_test.go`, `tests/integration/inspection/observation_reach_diagnostics_test.go`, `tests/integration/inspection/observation_test.go`, `tests/integration/inspection/query_auth_cursor_test.go`, `tests/integration/inspection/runtime_inventory_test.go`, `tests/integration/inspection/snapshot_budget_test.go`
- `01-unidirectional-layers-and-state-ownership#01.102`：`runtime/compress/checkpoint.go`, `runtime/compress/consumer.go`, `runtime/compress/gist.go`, `runtime/compress/window.go`, `runtime/compress/window_test.go`, `runtime/delivery/checkpoint.go`, `runtime/delivery/dispatch.go`, `runtime/delivery/facts.go`, `runtime/delivery/facts_test.go`, `runtime/delivery/restore.go`, `runtime/delivery/retry.go`, `runtime/delivery/settlement.go`, `runtime/checkpoint/anchored.go`, `runtime/checkpoint/chain.go`, `runtime/checkpoint/cuts.go`, `runtime/checkpoint/inputs.go`, `runtime/checkpoint/projection.go`, `runtime/checkpoint/quiet.go`, `runtime/checkpoint/quiet_test.go`, `runtime/checkpoint/replay.go`, `runtime/checkpoint/slices.go`, `assembly/age_fold.go`, `assembly/checkpoint.go`, `assembly/checkpoint_inputs.go`, `assembly/compress_checkpoint.go`, `assembly/compress_consumer.go`, `assembly/compress_mount.go`, `assembly/facts.go`, `assembly/host_delivery.go`, `assembly/host_delivery_checkpoint.go`, `assembly/invoke.go`, `assembly/lazy_session.go`, `assembly/lazy_session_test.go`, `assembly/prepare.go`, `assembly/replay_window.go`, `assembly/run.go`, `assembly/run_test.go`, `assembly/settle_turn.go`, `assembly/summary_gist.go`, `assembly/task_checkpoint.go`, `assembly/unanswered_chain.go`, `assembly/state_ownership_anchor_test.go`
- `01-unidirectional-layers-and-state-ownership#01.103`：`runtime/state/genregistry.go`, `runtime/state/genregistry_test.go`, `features/rl/capture.go`, `features/rl/lease_observer.go`, `features/rl/record.go`, `assembly/host.go`, `assembly/host_capture.go`, `assembly/host_diagnostics.go`, `assembly/host_document.go`, `assembly/host_face.go`, `assembly/host_model.go`, `assembly/host_reload.go`, `assembly/host_tools.go`, `assembly/read.go`, `assembly/request.go`, `assembly/run.go`, `assembly/run_test.go`, `assembly/skeleton_assert.go`, `assembly/tools.go`, `assembly/thin_root_anchor_test.go`
- `02-single-track-material-pipeline#02.201`：`api/plugin/delivery.go`, `api/plugin/governance.go`, `api/plugin/material.go`, `api/plugin/material_test.go`, `api/plugin/observe.go`, `api/plugin/phases.go`, `api/plugin/phases_test.go`, `api/plugin/skeleton_assert.go`, `api/plugin/single_track_anchor_test.go`, `features/evolution/governance/policy.go`, `features/evolution/governance/policy_test.go`, `features/evolution/governance/skeleton_assert.go`, `examples/contract/api_plugin/DeliveryRuler_example.go`, `examples/contract/api_plugin/Governor_example.go`, `examples/contract/api_plugin/ObservationSource_example.go`, `examples/contract/api_plugin/RiskPolicy_example.go`, `tests/integration/evolution/reflection_scope_watermark_test.go`
- `02-single-track-material-pipeline#02.202`：`api/plugin/observe.go`, `api/plugin/observe_duty.go`, `api/plugin/observe_test.go`, `api/plugin/skeleton_assert.go`, `assembly/host.go`, `assembly/host_delivery.go`, `assembly/host_diagnostics.go`, `assembly/host_document.go`, `assembly/host_reload.go`, `assembly/plugin_assembly_test.go`, `assembly/plugin_catalog.go`, `assembly/plugin_catalog_test.go`, `assembly/run.go`, `assembly/run_test.go`, `assembly/settle_turn.go`, `assembly/single_track_boot_anchor_test.go`, `assembly/skeleton_assert.go`, `assembly/tools.go`, `examples/contract/api_plugin/AuditSink_example.go`, `examples/contract/api_plugin/FactLookup_example.go`, `examples/contract/api_plugin/ObservationSink_example.go`, `examples/contract/api_plugin/Observer_example.go`, `examples/wechat-bot/smoke_harness_test.go`, `examples/wechat-bot/wechat_approval.go`, `features/telemetry/commit_observer.go`, `features/telemetry/commit_observer_test.go`, `features/telemetry/log_observer.go`, `features/telemetry/sdk_observer.go`, `features/telemetry/skeleton_assert.go`, `runtime/delivery/dispatch.go`, `tests/integration/acceptance/scenario_s04_test.go`, `tests/integration/acceptance/scenario_s15_test.go`, `tests/integration/capabilities/critical_calls_hold_through_formal_path_test.go`, `tests/integration/capabilities/event_integrity_test.go`, `tests/integration/capabilities/formal_loop_enforces_policy_test.go`, `tests/integration/evolution/reflection_scope_watermark_test.go`, `tests/integration/host/delivery_recovery_test.go`, `tests/integration/host/delivery_review_test.go`, `tests/integration/host/runtime_visibility_test.go`, `tests/integration/inspection/observation_reach_diagnostics_test.go`, `tests/integration/inspection/observation_test.go`, `tests/integration/journey/journey_policy_test.go`, `examples/wechat-bot/README.md`
- `03-sublinear-query-and-bounded-search#03.301`：`memory/search/store_searcher.go`, `memory/search/store_searcher_test.go`, `memory/search/fusion_test.go`, `memory/search/bounded_lru_anchor_test.go`
- `03-sublinear-query-and-bounded-search#03.302`：`memory/query_events.go`, `memory/ledger/segment_store.go`, `memory/ledger/segment_query_index.go`, `memory/ledger/segment_store_test.go`, `assembly/read.go`, `assembly/sublinear_query_anchor_test.go`
- `04-subagent-kernel-isomorphism#04.401`：`examples/cli-host/go.mod`, `examples/cli-host/go.sum`, `examples/wechat-bot/go.mod`, `examples/wechat-bot/go.sum`, `assembly/gomod_alignment_anchor_test.go`
- `04-subagent-kernel-isomorphism#04.402`：`tool/subagent/builder.go`, `tool/subagent/builder_test.go`, `tool/subagent/continuation.go`, `tool/subagent/continuation_test.go`, `tool/subagent/skeleton_assert.go`, `tool/subagent/tool.go`, `tool/subagent/tool_test.go`, `runtime/agent/delegate.go`, `assembly/host_tools.go`, `assembly/host_tools_test.go`, `assembly/tools.go`, `assembly/subagent_isomorphism_anchor_test.go`, `assembly/run.go`, `examples/contract/tool_subagent/Delegation_example.go`, `tests/integration/acceptance/scenario_s12_test.go`, `tests/integration/capabilities/delegation_face_binding_test.go`, `tests/integration/execution/subagent_call_test.go`, `tests/integration/execution/subagent_handoff_test.go`, `tests/integration/host/projection_assembly_test.go`, `tool/subagent/assemble.go`, `tool/subagent/assemble_test.go`, `tool/subagent/capture.go`, `tool/subagent/capture_test.go`, `tool/subagent/handoff.go`, `tool/subagent/handoff_test.go`, `tool/subagent/target.go`
- `05-honest-durable-storage#05.501`：`memory/ledger/atomic_store_test.go`, `memory/ledger/config.go`, `memory/ledger/doc.go`, `memory/ledger/journal.go`, `memory/ledger/rustviking_kv.go`, `memory/ledger/session_journal.go`, `memory/ledger/durability_barrier_anchor_test.go`, `memory/ledger/segment_store_test.go`, `tests/integration/history/storage_capabilities_test.go`
- `05-honest-durable-storage#05.502`：`docs/storage-durability-positioning.md`, `examples/wechat-bot/deploy/README.md`, `examples/wechat-bot/wizard.sh`, `tests/integration/history/storage_capabilities_test.go`, `tests/integration/history/honest_durability_anchor_test.go`
- `06-coherence-and-ratchet-closure#06.601`：`assembly/ratchet_surface_anchor_test.go`, `docs/EXTENSIONS.md`, `docs/GLOSSARY.md`, `docs/OPERATION.md`, `docs/api`, `docs/notes/trpc-fork-patch-assessment.md`, `docs/wiki/agent/agent-architecture.md`, `docs/wiki/memory/memory-architecture.md`, `docs/wiki/platform/agent-behavior-matrix.md`, `docs/wiki/platform/org-hot-reload.md`, `docs/wiki/platform/platform-subsystems.md`, `docs/wiki/platform/resource-ownership.md`, `docs/wiki/plugin/plugin-architecture.md`, `docs/wiki/tool/tool-architecture.md`, `golden/runtime/architecture.json`, `golden/runtime/scenarios.json`, `golden/runtime/spec_hygiene.json`, `scripts/gates/check_concept_budget.py`, `scripts/gates/doc_budget.json`, `scripts/gates/product_surface_baseline.json`, `scripts/gates/test_check_runtime_architecture.py`
- `06-coherence-and-ratchet-closure#06.602`：`assembly/purification_coherence_anchor_test.go`

### 架构禁止依赖边

- 禁止依赖边 `api_config -> assembly`：声明契约层严禁反向依赖组合根
- 禁止依赖边 `api_plugin -> assembly`：插件契约层严禁反向依赖组合根
- 禁止依赖边 `memory_ledger -> runtime_state`：持久存储层严禁反向依赖 runtime 层
- 禁止依赖边 `memory_ledger -> runtime_task`：持久存储层严禁反向依赖 runtime 层
- 禁止依赖边 `memory_ledger -> assembly`：持久存储层严禁反向依赖组合根
- 禁止依赖边 `memory_search -> runtime_state`：检索层严禁反向依赖 runtime 层
- 禁止依赖边 `memory_search -> runtime_task`：检索层严禁反向依赖 runtime 层
- 禁止依赖边 `memory_search -> assembly`：检索层严禁反向依赖组合根
- 禁止依赖边 `memory_replay -> runtime_state`：回放层严禁反向依赖 runtime 层
- 禁止依赖边 `memory_replay -> assembly`：回放层严禁反向依赖组合根
- 禁止依赖边 `runtime_checkpoint -> features_governance`：runtime 层严禁反向依赖 features 特性包
- 禁止依赖边 `runtime_checkpoint -> features_rl`：runtime 层严禁反向依赖 features 特性包
- 禁止依赖边 `runtime_checkpoint -> assembly`：检查点子系统严禁反向依赖组合根
- 禁止依赖边 `runtime_compress -> features_governance`：runtime 层严禁反向依赖 features 特性包
- 禁止依赖边 `runtime_compress -> assembly`：压缩子系统严禁反向依赖组合根
- 禁止依赖边 `runtime_delivery -> features_governance`：runtime 层严禁反向依赖 features 特性包
- 禁止依赖边 `runtime_delivery -> assembly`：交付子系统严禁反向依赖组合根
- 禁止依赖边 `runtime_query -> runtime_agent`：只读诊断投影严禁依赖回合执行器
- 禁止依赖边 `runtime_query -> features_governance`：runtime 层严禁反向依赖 features 特性包
- 禁止依赖边 `runtime_query -> assembly`：只读诊断投影严禁反向依赖组合根
- 禁止依赖边 `runtime_agent -> assembly`：执行内核严禁反向依赖组合根
- 禁止依赖边 `tool_subagent -> assembly`：子 Agent 适配层严禁反向依赖组合根

## D5 三级验收

- 一级直译症状锚：`go test ./assembly -run '^(TestPurifiedArchitectureInvariantsHoldThroughPublicBoot|TestPurifiedBootRefusesRemovedBypassesAndRustVikingBackend)$' -count=1 -v`（首日红日志 `acceptance/red/C13.txt`）
- 域级规格验收：各域 `specs/*/spec.md` 场景与 `acceptance/claims.tsv` 双向闭合
- 叶级三锚验收：每叶绑定正锚、负锚与非测试消费者锚并经 `leaf done` 落账

## 约束

- [C1] (MUST, witness=test) 单向分层闭锁与反向依赖归零：当 扫描全仓 Go 包导入图并经 SeatGovernanceSlice 装配治理检查点切片，则 memory/* 零导入 runtime/*、runtime/* 零导入 features/*，且 SeatGovernanceSlice 以窄结构契约完成绑定并在绑定失败时具名拒绝
- [C2] (MUST, witness=test) 压缩、交付与检查点子系统自持领域运行现场：当 通过真实 Assemble 启动会话并驱动年龄折叠、交付结算及休眠切点恢复，则 runtime/compress、runtime/delivery 与 runtime/checkpoint 各自直接持有领域运行状态与并发锁而不再接收散装闭包回调群，且恢复失败不泄漏半初始化槽位
- [C3] (MUST, witness=test) 代际与租约状态下沉后薄组合根字段预算闭锁：当 反射审计 assembly.Run 结构体定义并在真实宿主上执行配置热重载与轨迹租约采集，则 GenerationFaces/GenerationConsumer 归位 runtime/state、RL 租约归位 features/rl，assembly.Run 总字段数不高于 35 且非法重载零污染在役发布代
- [C4] (MUST, witness=test) Pipeline 管线内消费 Governor 与 PortDeliveryRuling 并退役 ObservationSource：当 通过 NewFlow 装配仅声明 Material() 的治理裁决与交付裁决插件并驱动 Pipeline，则 Pipeline 直接消费 p.governors 与 PortDeliveryRuling（TimingPreSideEffect/FailureFailClosed）且 api/plugin 中零残留 ObservationSource
- [C5] (MUST, witness=test) 宿主全量经 WithPlugins 单轨挂载治理、交付与观测并清零旁路接口：当 通过 assembly.Boot 仅经 WithPlugins 注入治理、交付裁决与事后观测插件并触发真实工具调用与交付，则 三类职责均经单一 Material 管线生效，交付裁决错误按 FailClosed 闭锁，且 WithPolicy/WithDeliveryRuler/WithObserver 与 ObservationSink/Observer 旁路在公开反射面彻底缺席
- [C6] (MUST, witness=test) StoreSearcher 单遍扫描、锁外嵌入与有界 LRU 淘汰：当 在配置 MaxCachedVectors 容量上限的 StoreSearcher 上执行混合检索并灌入超出上限的候选事件，则 单次 Search 对底层事件源仅执行一遍候选扫描、embedder.Embed 在锁外调用，且缓存严格不超容量上限并按 LRU 确定性淘汰最久未用项及已撤回项
- [C7] (MUST, witness=test) 分区事件派生摘要索引与 QueryEvents 亚线性定点解码：当 单分区写入大批量混合类型与时间跨度事件后执行带 EventTypes、MinTime/MaxTime 与 Limit 的无关键字 QueryEvents，则 存储层凭内存派生摘要索引完成预筛与排序分页，仅对命中的 Limit 条事件解码载荷字节，撤回事件即时从索引摘除
- [C8] (MUST, witness=test) 主仓与全部宿主示例 go.mod 的 trpc-agent-go 版本严格一致：当 核验根模块 go.mod、examples/cli-host/go.mod 与 examples/wechat-bot/go.mod 的 trpc-agent-go replace 与依赖版本，则 3 份 go.mod 统一锁定同一 v1.11.2-tagent.3 版本且依赖债务门禁零漂移通过
- [C9] (MUST, witness=test) 主子 Agent 同构运行于 runtime/agent 内核并拔除生产 trpc runner：当 主 Agent 委派子 Agent 执行工具回合与多轮续跑，且挂载尾部环境注入与治理插件，则 子 Agent 回合由 runtime/agent 同构内核驱动并一致接收尾部常驻 RoleSystem 动态上下文、ToolOrder 与单轨插件管线，且生产包零导入 trpc-agent-go/runner
- [C10] (MUST, witness=test) 持久日志建卷与 Rename 配对父目录 fsync 且移除单键 CLI 版 rustviking_kv：当 经 OpenTier 打开持久存储提交多键原子批次并触发段新建或快照原子 Rename，或传入已移除的 rustviking 后端名，则 文件 Sync 与新建/Rename 后均执行父目录 fsync 屏障（目录同步失败具名上浮），多键批次原子生效，且 rustviking 后端名被具名拒绝、rustviking_kv.go 物理移除
- [C11] (MUST, witness=test) 在册持久存储能力矩阵与部署文档诚实对齐多键原子与目录同步：当 运行存储能力集成矩阵并审计持久化定位文档与部署向导，则 所有在册持久后端均通过多键原子批写与父目录 fsync 屏障校验，且配置向导与文档零残留单键 CLI 版 rustviking 生产后端诱导
- [C12] (MUST, witness=test) 概念预算棘轮与公开产品面基线实质压降并同步契约快照：当 执行概念预算门禁、公开产品面门禁、架构依赖门禁与 API 文档一致性检查，则 exported_interfaces_max 下调至 <=78、new_max 保持 <=59、已退役旁路钩子从 product_surface_baseline.json 清退，且 Godoc 快照与权威文档零漂移
- [C13] (MUST, witness=test) 公共 Boot 入口五大纯化域端到端联合闭环：当 经公共 assembly.Boot 启动携带单轨 Material 插件、有界向量检索与子 Agent 委派的宿主并历经写入、检索、委派、检查点与重开恢复，则 薄组合根单向依赖、单轨治理/交付/观测、亚线性查询与有界 LRU、主子同构尾部动态上下文及父目录 fsync 持久屏障端到端同时成立
