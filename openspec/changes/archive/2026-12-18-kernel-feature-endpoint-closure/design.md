# Design: kernel-feature-endpoint-closure

## D1 症状与修法

| 症状编号 | 用户原话 | 修法路径 | 承载叶 |
|---|---|---|---|
| S1 | 让我们继续往下走，走出一条干净的路，走向框架的特性终点——健康的让没有计划的特性交给一个自由的未来；物理删除未接线的 continuationTable（subagent 定型为纯粹单轮全同构委派），剥离 assembly/Loop 的 rl 特权预扫描与专用 CaptureFace，收敛至纯三挂点 | ADR-01: 物理删除未接线的 tool/subagent/continuation.go 与 capture.go，恢复 assembly/tools.go 对声明式子 Agent exec/mcp_call/mcp_discover 工具与尾部动态 PromptSource 的同构装配，打通动态与声明式子 Agent 的实例级 Flow 治理继承与 FactObserver 单次规范观测；剥离 runtime/agent.Loop.SetCapture 与 assembly 预扫描 openTrajectoryCapture，使 rl.Module 完全经 RequestHook、FactObserver 与 Bundle.Close 自包含运作。；ADR-02: 在 features/evolution/meditation.Module.Build 内经标准 ModuleEnv 端口闭环实例化并驱动 Reflection 状态机，将放电与水位推进编码为链上可重放事实以保证崩溃恢复幂等；同时移除 assembly.DiagnosticReport 中硬编码的 Reflection/Training/Telemetry 具象字段，改由 api/plugin 可选模块诊断接口汇总为 Modules map[string]any。；ADR-03: 物理移除 api/config.MeditationSpec/TelemetrySpec 及 assembly/host_document.go 中 meditation/governance/telemetry/storage 向 plugins 的隐式兼容糖，清零 golden/runtime/schema_allowlist.json 例外并迁移 wechat-bot YAML 至纯 plugins 声明；将带完整会话地址的审批事实与快照统一落入 durable.Session(addr)；约定前置 governance 命中 hold 时在 CallPayload.Meta 标记待审意图交由后序 approval 统一建单返回带 ref 的 VerdictHold（未挂载 approval 时 fail-closed 转 VerdictDeny）。；ADR-04: 在 runtime/checkpoint.Consumer 内以统一的提交-快照读写围栏包裹 FactStore.Append+ApplyFact 与 CheckpointScope 的 Scan(cut)+Snapshot，保证 cutSeq 与全体 StatefulConsumer 内存状态严格原子对应；RestoreScope 第一阶段仅以 HeadersOnly 扫描帧头并按身份读取 checkpoint 帧，仅对 Seq > minCutSeq 的未快照尾部业务帧读取正文重放。；ADR-05: 在 memory/ledger 中禁止对已归档 history.log 执行静默尾截断、收紧 active.log 半帧截断判据、为 ReadSlice 补齐整帧 CRC32C 与 PayloadSHA256 校验并限制冷 Scope 驻留索引上限；在 memory/search 中将向量缓存改为支持冷 protected 降级回 probation 的双段 SLRU 且随翻页窗口扩展双腿 TopK；在 Run.Close 中移除 StopResidentsWithin 后的强制无界 consumers.Stop()，有界排空常驻循环、投递重试与受控子任务并覆盖全活跃作用域检查点。 | `03-three-hooks-modules-and-zero-compat-config#03.302`, `04-isomorphic-agent-and-subagent-endpoint#04.401`, `04-isomorphic-agent-and-subagent-endpoint#04.402`, `05-zero-compat-assembly-and-host-closure#05.501`, `05-zero-compat-assembly-and-host-closure#05.502` |
| S2 | 我们的核心应该是小而精美的，有所接受，遇上问题时保持充分的开放性；不做兼容，有不合理的或者过时的机制就清理；五域一次封顶，甚至没有版本后缀 | ADR-01: 物理删除未接线的 tool/subagent/continuation.go 与 capture.go，恢复 assembly/tools.go 对声明式子 Agent exec/mcp_call/mcp_discover 工具与尾部动态 PromptSource 的同构装配，打通动态与声明式子 Agent 的实例级 Flow 治理继承与 FactObserver 单次规范观测；剥离 runtime/agent.Loop.SetCapture 与 assembly 预扫描 openTrajectoryCapture，使 rl.Module 完全经 RequestHook、FactObserver 与 Bundle.Close 自包含运作。；ADR-02: 在 features/evolution/meditation.Module.Build 内经标准 ModuleEnv 端口闭环实例化并驱动 Reflection 状态机，将放电与水位推进编码为链上可重放事实以保证崩溃恢复幂等；同时移除 assembly.DiagnosticReport 中硬编码的 Reflection/Training/Telemetry 具象字段，改由 api/plugin 可选模块诊断接口汇总为 Modules map[string]any。；ADR-03: 物理移除 api/config.MeditationSpec/TelemetrySpec 及 assembly/host_document.go 中 meditation/governance/telemetry/storage 向 plugins 的隐式兼容糖，清零 golden/runtime/schema_allowlist.json 例外并迁移 wechat-bot YAML 至纯 plugins 声明；将带完整会话地址的审批事实与快照统一落入 durable.Session(addr)；约定前置 governance 命中 hold 时在 CallPayload.Meta 标记待审意图交由后序 approval 统一建单返回带 ref 的 VerdictHold（未挂载 approval 时 fail-closed 转 VerdictDeny）。；ADR-04: 在 runtime/checkpoint.Consumer 内以统一的提交-快照读写围栏包裹 FactStore.Append+ApplyFact 与 CheckpointScope 的 Scan(cut)+Snapshot，保证 cutSeq 与全体 StatefulConsumer 内存状态严格原子对应；RestoreScope 第一阶段仅以 HeadersOnly 扫描帧头并按身份读取 checkpoint 帧，仅对 Seq > minCutSeq 的未快照尾部业务帧读取正文重放。；ADR-05: 在 memory/ledger 中禁止对已归档 history.log 执行静默尾截断、收紧 active.log 半帧截断判据、为 ReadSlice 补齐整帧 CRC32C 与 PayloadSHA256 校验并限制冷 Scope 驻留索引上限；在 memory/search 中将向量缓存改为支持冷 protected 降级回 probation 的双段 SLRU 且随翻页窗口扩展双腿 TopK；在 Run.Close 中移除 StopResidentsWithin 后的强制无界 consumers.Stop()，有界排空常驻循环、投递重试与受控子任务并覆盖全活跃作用域检查点。 | `01-factstore-and-search-purity#01.101`, `01-factstore-and-search-purity#01.102`, `02-checkpoint-fence-and-approval-scope#02.201`, `04-isomorphic-agent-and-subagent-endpoint#04.401`, `04-isomorphic-agent-and-subagent-endpoint#04.402`, `05-zero-compat-assembly-and-host-closure#05.501`, `05-zero-compat-assembly-and-host-closure#05.502` |
| S3 | 在 meditation.Module 内闭环启动 Reflection 并将放电与水位推进落为链上可重放事实；将 Diagnostics 特性专属字段泛化为通用模块读数表 | ADR-01: 物理删除未接线的 tool/subagent/continuation.go 与 capture.go，恢复 assembly/tools.go 对声明式子 Agent exec/mcp_call/mcp_discover 工具与尾部动态 PromptSource 的同构装配，打通动态与声明式子 Agent 的实例级 Flow 治理继承与 FactObserver 单次规范观测；剥离 runtime/agent.Loop.SetCapture 与 assembly 预扫描 openTrajectoryCapture，使 rl.Module 完全经 RequestHook、FactObserver 与 Bundle.Close 自包含运作。；ADR-02: 在 features/evolution/meditation.Module.Build 内经标准 ModuleEnv 端口闭环实例化并驱动 Reflection 状态机，将放电与水位推进编码为链上可重放事实以保证崩溃恢复幂等；同时移除 assembly.DiagnosticReport 中硬编码的 Reflection/Training/Telemetry 具象字段，改由 api/plugin 可选模块诊断接口汇总为 Modules map[string]any。；ADR-03: 物理移除 api/config.MeditationSpec/TelemetrySpec 及 assembly/host_document.go 中 meditation/governance/telemetry/storage 向 plugins 的隐式兼容糖，清零 golden/runtime/schema_allowlist.json 例外并迁移 wechat-bot YAML 至纯 plugins 声明；将带完整会话地址的审批事实与快照统一落入 durable.Session(addr)；约定前置 governance 命中 hold 时在 CallPayload.Meta 标记待审意图交由后序 approval 统一建单返回带 ref 的 VerdictHold（未挂载 approval 时 fail-closed 转 VerdictDeny）。；ADR-04: 在 runtime/checkpoint.Consumer 内以统一的提交-快照读写围栏包裹 FactStore.Append+ApplyFact 与 CheckpointScope 的 Scan(cut)+Snapshot，保证 cutSeq 与全体 StatefulConsumer 内存状态严格原子对应；RestoreScope 第一阶段仅以 HeadersOnly 扫描帧头并按身份读取 checkpoint 帧，仅对 Seq > minCutSeq 的未快照尾部业务帧读取正文重放。；ADR-05: 在 memory/ledger 中禁止对已归档 history.log 执行静默尾截断、收紧 active.log 半帧截断判据、为 ReadSlice 补齐整帧 CRC32C 与 PayloadSHA256 校验并限制冷 Scope 驻留索引上限；在 memory/search 中将向量缓存改为支持冷 protected 降级回 probation 的双段 SLRU 且随翻页窗口扩展双腿 TopK；在 Run.Close 中移除 StopResidentsWithin 后的强制无界 consumers.Stop()，有界排空常驻循环、投递重试与受控子任务并覆盖全活跃作用域检查点。 | `03-three-hooks-modules-and-zero-compat-config#03.301`, `03-three-hooks-modules-and-zero-compat-config#03.302`, `05-zero-compat-assembly-and-host-closure#05.501`, `05-zero-compat-assembly-and-host-closure#05.502` |
| S4 | 删除全部专属配置节语法糖（meditation/governance/telemetry/storage）并清零 schema_allowlist 例外（迁移 wechat-bot YAML 至 plugins:）；approval 归位单作用域；governance hold 交 approval 统一建单 | ADR-01: 物理删除未接线的 tool/subagent/continuation.go 与 capture.go，恢复 assembly/tools.go 对声明式子 Agent exec/mcp_call/mcp_discover 工具与尾部动态 PromptSource 的同构装配，打通动态与声明式子 Agent 的实例级 Flow 治理继承与 FactObserver 单次规范观测；剥离 runtime/agent.Loop.SetCapture 与 assembly 预扫描 openTrajectoryCapture，使 rl.Module 完全经 RequestHook、FactObserver 与 Bundle.Close 自包含运作。；ADR-02: 在 features/evolution/meditation.Module.Build 内经标准 ModuleEnv 端口闭环实例化并驱动 Reflection 状态机，将放电与水位推进编码为链上可重放事实以保证崩溃恢复幂等；同时移除 assembly.DiagnosticReport 中硬编码的 Reflection/Training/Telemetry 具象字段，改由 api/plugin 可选模块诊断接口汇总为 Modules map[string]any。；ADR-03: 物理移除 api/config.MeditationSpec/TelemetrySpec 及 assembly/host_document.go 中 meditation/governance/telemetry/storage 向 plugins 的隐式兼容糖，清零 golden/runtime/schema_allowlist.json 例外并迁移 wechat-bot YAML 至纯 plugins 声明；将带完整会话地址的审批事实与快照统一落入 durable.Session(addr)；约定前置 governance 命中 hold 时在 CallPayload.Meta 标记待审意图交由后序 approval 统一建单返回带 ref 的 VerdictHold（未挂载 approval 时 fail-closed 转 VerdictDeny）。；ADR-04: 在 runtime/checkpoint.Consumer 内以统一的提交-快照读写围栏包裹 FactStore.Append+ApplyFact 与 CheckpointScope 的 Scan(cut)+Snapshot，保证 cutSeq 与全体 StatefulConsumer 内存状态严格原子对应；RestoreScope 第一阶段仅以 HeadersOnly 扫描帧头并按身份读取 checkpoint 帧，仅对 Seq > minCutSeq 的未快照尾部业务帧读取正文重放。；ADR-05: 在 memory/ledger 中禁止对已归档 history.log 执行静默尾截断、收紧 active.log 半帧截断判据、为 ReadSlice 补齐整帧 CRC32C 与 PayloadSHA256 校验并限制冷 Scope 驻留索引上限；在 memory/search 中将向量缓存改为支持冷 protected 降级回 probation 的双段 SLRU 且随翻页窗口扩展双腿 TopK；在 Run.Close 中移除 StopResidentsWithin 后的强制无界 consumers.Stop()，有界排空常驻循环、投递重试与受控子任务并覆盖全活跃作用域检查点。 | `02-checkpoint-fence-and-approval-scope#02.202`, `03-three-hooks-modules-and-zero-compat-config#03.301`, `05-zero-compat-assembly-and-host-closure#05.501`, `05-zero-compat-assembly-and-host-closure#05.502` |

## ADR 架构决策记录

### ADR-01：剪除 subagent 多轮 continuation 孤岛与 rl 内核专口，定型单轮全同构委派与纯三挂点采集（高风险）

- **决策**：物理删除未接线的 tool/subagent/continuation.go 与 capture.go，恢复 assembly/tools.go 对声明式子 Agent exec/mcp_call/mcp_discover 工具与尾部动态 PromptSource 的同构装配，打通动态与声明式子 Agent 的实例级 Flow 治理继承与 FactObserver 单次规范观测；剥离 runtime/agent.Loop.SetCapture 与 assembly 预扫描 openTrajectoryCapture，使 rl.Module 完全经 RequestHook、FactObserver 与 Bundle.Close 自包含运作。
- **否决备选方案**：新增内置 send 续接工具把 continuationTable 强行接入组合根（否决理由：违背把未计划特性交给自由未来的收敛原则，扩大核心工具与状态机负担）；保留 Loop.SetCapture 内核专口仅修补子 Agent 重复 Seal（否决理由：为单一可选模块保留非三挂点的内核专用录制通道，破坏三挂点唯一扩展轨道）
- **权衡**：舍弃内核中半截未接通的多轮 task 续接预设与专用轨迹钩子，换取主/子执行核 100% 同构与零特权扩展面，把多轮长会话编排与训练环路健康交给外部插件自由实现。
- **承载叶**：`03-three-hooks-modules-and-zero-compat-config#03.302`, `04-isomorphic-agent-and-subagent-endpoint#04.401`, `04-isomorphic-agent-and-subagent-endpoint#04.402`, `05-zero-compat-assembly-and-host-closure#05.501`

### ADR-02：闭环 meditation 链上可重放反思状态机，并将组合根 Diagnostics 泛化为通用模块读数表（高风险）

- **决策**：在 features/evolution/meditation.Module.Build 内经标准 ModuleEnv 端口闭环实例化并驱动 Reflection 状态机，将放电与水位推进编码为链上可重放事实以保证崩溃恢复幂等；同时移除 assembly.DiagnosticReport 中硬编码的 Reflection/Training/Telemetry 具象字段，改由 api/plugin 可选模块诊断接口汇总为 Modules map[string]any。
- **否决备选方案**：保留 assembly/diagnostics.go 中的 Reflection/Training/Telemetry 具象结构体（否决理由：使静态组合根永久硬编码三个特定模块类型，违反内外平权与零特性名耦合纪律）；从核心仓直接删除 meditation 模块（否决理由：wechat-bot 现行线上配置已在消费冥想能力，闭环其三挂点实现即可兼顾功能与纯度）
- **权衡**：修改 DiagnosticReport 结构并要求选装模块自报读数，换取 wechat-bot 线上冥想能力真实闭环以及 assembly 组合根对具体特性名的彻底零感知。
- **承载叶**：`03-three-hooks-modules-and-zero-compat-config#03.301`, `03-three-hooks-modules-and-zero-compat-config#03.302`, `05-zero-compat-assembly-and-host-closure#05.501`, `05-zero-compat-assembly-and-host-closure#05.502`

### ADR-03：清零全部旧特性专属配置节兼容糖，对齐 approval 单作用域与 governance hold 协同建单（高风险）

- **决策**：物理移除 api/config.MeditationSpec/TelemetrySpec 及 assembly/host_document.go 中 meditation/governance/telemetry/storage 向 plugins 的隐式兼容糖，清零 golden/runtime/schema_allowlist.json 例外并迁移 wechat-bot YAML 至纯 plugins 声明；将带完整会话地址的审批事实与快照统一落入 durable.Session(addr)；约定前置 governance 命中 hold 时在 CallPayload.Meta 标记待审意图交由后序 approval 统一建单返回带 ref 的 VerdictHold（未挂载 approval 时 fail-closed 转 VerdictDeny）。
- **否决备选方案**：保留 host_document.go 与 schema_allowlist.json 的旧配置兼容糖（否决理由：违背不做兼容原则，使 ADR-0006 R1 长期背负历史豁免并维持双套解码路径）；让 governance 直接持有 ApprovalManager 具体指针建单（否决理由：制造 features/evolution/governance 到具体审批管理器的硬耦合，破坏 PreHook 代数串联正交性）
- **权衡**：要求宿主 YAML 一次性迁移至标准 plugins 列表且不再容忍旧专属节，彻底根除双轨配置债务、无审批单死锁挂起与跨作用域已拒审批复活。
- **承载叶**：`02-checkpoint-fence-and-approval-scope#02.202`, `03-three-hooks-modules-and-zero-compat-config#03.301`, `05-zero-compat-assembly-and-host-closure#05.501`, `05-zero-compat-assembly-and-host-closure#05.502`

### ADR-04：建立 checkpoint 提交-快照原子写围栏与两阶段帧头优先按需冷启动恢复（常规）

- **决策**：在 runtime/checkpoint.Consumer 内以统一的提交-快照读写围栏包裹 FactStore.Append+ApplyFact 与 CheckpointScope 的 Scan(cut)+Snapshot，保证 cutSeq 与全体 StatefulConsumer 内存状态严格原子对应；RestoreScope 第一阶段仅以 HeadersOnly 扫描帧头并按身份读取 checkpoint 帧，仅对 Seq > minCutSeq 的未快照尾部业务帧读取正文重放。
- **否决备选方案**：维持无锁分离的 Append 与 ApplyFact 仅调整注释措辞（否决理由：并发拍快照在原理上仍会落盘 CutSeq=K 与 K-1 消费者状态导致重启永久丢事实）
- **权衡**：在线提交与同 Scope 快照之间引入轻量围栏同步，彻底根除并发撕裂丢事实/重放缺陷，并将休眠已快照会话的冷启动正文磁盘读取降为零。
- **承载叶**：`02-checkpoint-fence-and-approval-scope#02.201`, `05-zero-compat-assembly-and-host-closure#05.501`

### ADR-05：封闭单层 FactStore 归档与切片校验、修复 StoreSearcher 双段 SLRU 降级淘汰并兑现 Close 有界真排空（常规）

- **决策**：在 memory/ledger 中禁止对已归档 history.log 执行静默尾截断、收紧 active.log 半帧截断判据、为 ReadSlice 补齐整帧 CRC32C 与 PayloadSHA256 校验并限制冷 Scope 驻留索引上限；在 memory/search 中将向量缓存改为支持冷 protected 降级回 probation 的双段 SLRU 且随翻页窗口扩展双腿 TopK；在 Run.Close 中移除 StopResidentsWithin 后的强制无界 consumers.Stop()，有界排空常驻循环、投递重试与受控子任务并覆盖全活跃作用域检查点。
- **否决备选方案**：允许 ReadSlice 跳过帧校验以追求局部少读字节（否决理由：违背单层 FactStore 损坏必具名报 ErrArchiveCorrupt 的核心持久契约）
- **权衡**：ReadSlice 读取大事件切片时需校验所属帧摘要，换取 recall_get 零脏字节穿透、检索缓存工作集切换不僵死以及进程重启排空确定性。
- **承载叶**：`01-factstore-and-search-purity#01.101`, `01-factstore-and-search-purity#01.102`, `04-isomorphic-agent-and-subagent-endpoint#04.401`, `05-zero-compat-assembly-and-host-closure#05.501`

## 架构组件端口与状态主权增量

- **strict_edges**：关闭

### 模块与端口增量

| 模块 (Op) | 路径前缀 | 端口 (Op / Breaking) | 签名 | 公开符号 | 承载叶 |
|---|---|---|---|---|---|
| `memory_ledger` (`~ modify`) | `memory/ledger` | `SingleLayerFactStoreEngine` (`~ modify`, compat) | Append / ReadSlice / Scan / RotateToHistory | `Append`, `ReadSlice`, `Scan`, `RotateToHistory` | `01-factstore-and-search-purity#01.101` |
| `memory_search` (`~ modify`) | `memory/search` | `ScanResistantStoreSearcher` (`~ modify`, compat) | StoreSearcher / NewStoreSearcher / SetMaxCachedVectors / Search | `StoreSearcher`, `NewStoreSearcher`, `SetMaxCachedVectors`, `Search` | `01-factstore-and-search-purity#01.102` |
| `runtime_checkpoint` (`~ modify`) | `runtime/checkpoint` | `AtomicCheckpointCoordinator` (`~ modify`, compat) | Consumer / NewConsumer / ApplyFact / CheckpointScope / RestoreScope | `Consumer`, `NewConsumer`, `ApplyFact`, `CheckpointScope`, `RestoreScope` | `02-checkpoint-fence-and-approval-scope#02.201` |
| `runtime_approval` (`~ modify`) | `runtime/task/approval` | `SingleScopeApprovalBook` (`~ modify`, compat) | ApprovalManager / NewApprovalManager / Apply / Snapshot | `ApprovalManager`, `NewApprovalManager`, `Apply`, `Snapshot` | `02-checkpoint-fence-and-approval-scope#02.202` |
| `api_plugin` (`~ modify`) | `api/plugin` | `ThreeHooksModuleAndDiagnosticsContract` (`~ modify`, compat) | PreHook / PostHook / Module / Bundle / Flow / NewFlow | `PreHook`, `PostHook`, `Module`, `Bundle`, `Flow`, `NewFlow` | `03-three-hooks-modules-and-zero-compat-config#03.301` |
| `features_governance` (`~ modify`) | `features/evolution/governance` | `GovernancePolicyModule` (`~ modify`, compat) | Policy / NewPolicy / PreCall | `Policy`, `NewPolicy`, `PreCall` | `03-three-hooks-modules-and-zero-compat-config#03.301` |
| `features_meditation` (`~ modify`) | `features/evolution/meditation` | `ReplayableMeditationModule` (`~ modify`, compat) | Module / NewModule / Reflection / NewReflection | `Module`, `NewModule`, `Reflection`, `NewReflection` | `03-three-hooks-modules-and-zero-compat-config#03.302` |
| `features_rl` (`~ modify`) | `features/rl` | `ThreeHooksRLCaptureModule` (`~ modify`, compat) | ModuleParams / DecodeModuleParams / TrajectoryCapture | `ModuleParams`, `DecodeModuleParams`, `TrajectoryCapture` | `03-three-hooks-modules-and-zero-compat-config#03.302`, `05-zero-compat-assembly-and-host-closure#05.501` |
| `runtime_agent` (`~ modify`) | `runtime/agent` | `IsomorphicAgentLoopPort` (`~ modify`, BREAKING) | NewLoop / Delegator / NewDelegator / Consumers / NewConsumers | `NewLoop`, `Delegator`, `NewDelegator`, `Consumers`, `NewConsumers` | `04-isomorphic-agent-and-subagent-endpoint#04.401`, `05-zero-compat-assembly-and-host-closure#05.501` |
| `tool_subagent` (`~ modify`) | `tool/subagent` | `SingleTurnIsomorphicSubagentPort` (`~ modify`, BREAKING) | Tool / NewTool / Target / NewTarget / Builder | `Tool`, `NewTool`, `Target`, `NewTarget`, `Builder` | `04-isomorphic-agent-and-subagent-endpoint#04.402` |
| `api_config` (`~ modify`) | `api/config` | `ZeroCompatGenericConfigPort` (`~ modify`, BREAKING) | Declaration / AgentSpec / PluginMount | `Declaration`, `AgentSpec`, `PluginMount` | `05-zero-compat-assembly-and-host-closure#05.501` |
| `assembly` (`~ modify`) | `assembly` | `ZeroSpecialCaseStaticAssemblyPort` (`~ modify`, BREAKING) | Host / Boot / Run / Assemble / Diagnostics | `Host`, `Boot`, `Run`, `Assemble`, `Diagnostics` | `05-zero-compat-assembly-and-host-closure#05.501` |

### 依赖边增量

| 依赖边 | Op | 契约 | 理由 | 承载叶 |
|---|---|---|---|---|
| `assembly -> features_rl` | `~ modify` | `仅在 assembly/modules.go 统一注册 rl.Module，剥离 openTrajectoryCapture 单实例预扫描与 Loop.SetCapture 专口接线` | 解除组合根与执行核对 rl 模块的特权感知，使轨迹采集回归纯三挂点平权模块 | `03-three-hooks-modules-and-zero-compat-config#03.302`, `05-zero-compat-assembly-and-host-closure#05.501` |
| `assembly -> tool_subagent` | `~ modify` | `单返回值 subagent.NewTool/NewTarget 绑定完整声明工具集（含 exec/mcp_*）与同构 PromptSource，无 continuationTable` | 消除半截未接线多轮续接表并修复线上声明式子 Agent 工具静默剥离 | `04-isomorphic-agent-and-subagent-endpoint#04.402` |
| `assembly -> api_plugin` | `~ modify` | `通过统一 Registry.BuildAll 构建模块并经通用模块诊断接口汇总 Diagnostics` | 彻底移除组合根对具体插件消费者的指针类型强转与专属诊断结构体 | `03-three-hooks-modules-and-zero-compat-config#03.301`, `05-zero-compat-assembly-and-host-closure#05.501` |

### 状态主权表（Authority / Projection）

| 状态ID | 类型 | Op | 载体 | 承载模块 | derived_from | invalidated_by | rebuilt_by | 承载叶 |
|---|---|---|---|---|---|---|---|---|
| `scoped_single_layer_fact_log` | `authority` | `~ modify` | `memory/ledger 每 Scope 单层 CRC32C 帧日志 active.log 与不可截断的已封存归档 history.log` | `memory_ledger` | - | FactStore.Append 原子追加与 RotateToHistory 归档封存 | 重开 Scope 时对 history.log 严格零截断验帧，对 active.log 仅回滚文件最末半写尾帧，ReadSlice 强制校验所属帧摘要 | `01-factstore-and-search-purity#01.101` |
| `scoped_frame_header_index` | `projection` | `~ modify` | `memory/ledger 有界 LRU 驻留的每 Scope 紧凑帧头偏移内存索引` | `memory_ledger` | scoped_single_layer_fact_log | Append | buildScopeIndex | `01-factstore-and-search-purity#01.101` |
| `scan_resistant_vector_cache` | `projection` | `~ modify` | `memory/search 支持冷 protected 降级回 probation 的双段有界 SLRU 向量嵌入缓存` | `memory_search` | scoped_single_layer_fact_log#embeddings | SetMaxCachedVectors | Search | `01-factstore-and-search-purity#01.102` |
| `consumer_scope_watermarks` | `projection` | `~ modify` | `runtime/checkpoint 原子围栏保护下的 (consumer, scope) 二维进度水位与显式空态检查点` | `runtime_checkpoint` | scoped_single_layer_fact_log#checkpoints | ApplyFact | RestoreScope | `02-checkpoint-fence-and-approval-scope#02.201` |
| `scoped_approval_book` | `projection` | `~ modify` | `runtime/task/approval 与会话单作用域严格对齐的审批请求内存账本` | `runtime_approval` | scoped_single_layer_fact_log#approvals | Apply | Restore | `02-checkpoint-fence-and-approval-scope#02.202` |

## 核心逻辑增量（时序分叉与状态机异常三态）

#### 时序分叉 SEQ-01：主/子 Agent 全工具面同构装配、governance hold 协同建单与全事实单次 PostHook 观测

- **参与者**：assembly、tool_subagent、runtime_agent、api_plugin、features_governance、runtime_approval | **等价性**：`behavioral_change` | **承载叶**：`02-checkpoint-fence-and-approval-scope#02.202`, `03-three-hooks-modules-and-zero-compat-config#03.301`, `03-three-hooks-modules-and-zero-compat-config#03.302`, `04-isomorphic-agent-and-subagent-endpoint#04.401`, `04-isomorphic-agent-and-subagent-endpoint#04.402`, `05-zero-compat-assembly-and-host-closure#05.501`
- **共享前置（shared_prefix）**：`assembly -> api_plugin`: 启动期仅按标准 plugins 列表调用 Registry.BuildAll 构造模块，拒绝一切旧特性专属配置节
- **分叉点（divergence_point）**：声明式与动态子 Agent 的工具面构建、governance hold 审批建单及事实提交后 FactObserver 触发路径

| 维度 | 变更前（Before） | 变更后（After） |
|---|---|---|
| 守卫条件 | assemblyOf 硬编码剥离 exec/mcp_call/mcp_discover 且丢弃未接线 continuationTable；governance hold 无单直接短路后序 approval；动态子 Agent 空 Flow 遮蔽继承且 observeOnce 只查静态 bindings 漏跑 FactObserver | 剪除 continuation 孤岛并完整保留声明式子 Agent 工具集与尾部动态 PromptSource；governance hold 标记待审元数据交由 approval 统一建单返回带 ref 的 VerdictHold；Loop 从实例级绑定解析 Flow 并以规范事件体触发全部提交事实的 FactObserver |
| 控制流分支 | `assembly -> tool_subagent`: assemblyOf 静默跳过 exec 与 mcp_* 工具且 instructionOf 吞错写入链首静态消息；`features_governance -> api_plugin`: PreCall 返回无 ref 的 VerdictHold 直接短路 ComposePre，后序 approval 模块不运行建单；`runtime_agent -> api_plugin`: observeOnce 查静态 bindings 未命中动态子 Agent 且裸序列化 Message 导致 compress 观察报错 | `assembly -> tool_subagent`: 单轮委派完整挂载目标 Agent 声明的 exec/mcp_*/file/recall 工具与尾部动态 PromptSource；`features_governance -> runtime_approval`: 经 CallPayload 待审元数据将 hold 意图透传至 approval.PreCall 幂等建单并返回真实审批 ref（无审批器时 fail-closed 转 Deny）；`runtime_agent -> api_plugin`: 主/子 Agent 共享同一实例级 Flow 与规范事件体编码，每条已落盘事实精确执行一次 PostHook 观测链（含遥测、压缩与 RL） |

- **共享收尾（shared_suffix）**：`assembly -> runtime_agent`: Host.Close 在排空预算内有界等待常驻循环与受控子任务自然收束并落盘全活跃作用域检查点

#### 状态机 SM-01：原子围栏检查点、单作用域审批与有界停机排空生命周期状态机

- **状态集**：`BootHeaderRestored`, `RunningUnderCommitFence`, `QuiescingWithinDeadline`, `CheckpointedAndClosed`
- **不变量**：
  - 同一 Scope 内 FactStore.Append+ApplyFact 与 CheckpointScope 的 Scan(cut)+Snapshot 严格互斥，CutSeq 精确等于全体 StatefulConsumer 已折叠的最后一条业务事实序号
  - 冷启动 RestoreScope 先以 HeadersOnly 定位各消费者 cutSeq，休眠已覆盖会话零业务正文读取；会话审批请求与裁决事实同落 Session(addr)，重启绝不逆转已裁决状态
  - Run.Close 在 deadline 内允许在途回合与受控子任务自然排空，不提前强行 cancel 腰斩；超时未收束写入者在有界时间内记入 Unsettled 返回而绝不永久挂起

| 转移 | 状态迁移 | 事件 / 守卫 / 动作 | 异常后置 disk | 异常后置 memory | 异常后置 retry | 承载叶 |
|---|---|---|---|---|---|---|
| `T1_HeaderFirstRestore` (`~ modify`) | `BootHeaderRestored -> RunningUnderCommitFence` | `Assemble 启动期执行 RestoreAll 恢复框架与各会话作用域状态` / history.log 与 checkpoint 帧完整无损且会话审批快照属于同一作用域 / 两阶段恢复：先 HeadersOnly 读帧头并解码末尾 checkpoint 恢复各消费者快照，仅对 Seq > minCutSeq 的尾部业务帧按需读盘调用 Apply | history.log 截断或中部损坏绝不执行 truncateTail，磁盘原始字节 100% 原样保留 | 返回具名 ErrArchiveCorrupt 或 ErrCorruptSlice，拒绝构造半恢复状态的 Run 实例并关闭已建模块 | 修复或替换损坏存储根后重新 Boot 可按确定性水位恢复 | `01-factstore-and-search-purity#01.101`, `02-checkpoint-fence-and-approval-scope#02.201`, `02-checkpoint-fence-and-approval-scope#02.202` |
| `T2_AtomicCommitAndSnapshot` (`~ modify`) | `RunningUnderCommitFence -> RunningUnderCommitFence` | `并发执行业务/审批/冥想放电事实提交与 CheckpointScope 快照落盘` / 获取目标 Scope 提交-快照围栏锁且全部注册 StatefulConsumer 返回非空合法 JSON 快照 / 在线提交在同一围栏内完成 Append 与 ApplyFact；快照在排他围栏内读取精确 cutSeq 并一次性拍下全体消费者一致内存切片写入 checkpoint 帧 | 任一消费者 Snapshot 失败或编码非法时在 Append 前中止，不写入撕裂或半截 checkpoint 帧 | 各消费者内存水位维持提交前一致值，无跨消费者状态偏斜 | 下一次 CheckpointScope 或停机快照可从同一连续事实链重新生成完整切口 | `02-checkpoint-fence-and-approval-scope#02.201`, `03-three-hooks-modules-and-zero-compat-config#03.302`, `05-zero-compat-assembly-and-host-closure#05.501` |
| `T3_BoundedGracefulClose` (`~ modify`) | `RunningUnderCommitFence -> CheckpointedAndClosed` | `调用 Host.Close / Run.Close 触发进程级排空停机` / 按 CloseRequest 解析截止时间 deadline 并置 closing 围栏拒收新请求 / 在 deadline 预算内等待常驻会话循环、受控子 Agent 委派与投递循环自然收束（不紧调无界 Stop 提前腰斩或死等），落盘 Framework 与全部受触碰会话检查点后按逆序关闭模块 Flow 与 FactStore | 已排空作用域的最终检查点完整 fsync 落盘，FactStore 关闭后无悬挂后台协程写入 | 超时仍未响应底层取消的阻塞写入者被记入 DrainReport.Unsettled 并在 deadline 有界返回 | 新进程重启 Boot 后直接从落盘检查点与尾部事实无缝接续未完成义务 | `04-isomorphic-agent-and-subagent-endpoint#04.401`, `04-isomorphic-agent-and-subagent-endpoint#04.402`, `05-zero-compat-assembly-and-host-closure#05.501` |

## D2 域表

| 域 | 职责 | 依赖 | 被依赖方 | 接口面 | 禁止 |
|---|---|---|---|---|---|
| 01-factstore-and-search-purity | 封闭 memory/ledger 在 history.log 静默尾截断、active.log 中部帧长越界截断与 ReadSlice 裸读无校验上的持久契约缺口并为冷休眠 Scope 索引设界；修复 memory/search 向量缓存 protected 段永久僵死、深翻页单腿硬截断及分页/重放预算整数溢出 | 无 | 02-checkpoint-fence-and-approval-scope、03-three-hooks-modules-and-zero-compat-config、04-isomorphic-agent-and-subagent-endpoint、05-zero-compat-assembly-and-host-closure | memory/ledger.OpenFactStore / FactStore.ReadSlice / memory/search.StoreSearcher / memory/replay.ReplayProjection | 禁止新增 api/durable 接口方法造成多余抽象、禁止对已归档 history.log 执行任何静默 Truncate、禁止保留无降级路径的锁死 protected 向量槽 |
| 02-checkpoint-fence-and-approval-scope | 闭合 runtime/checkpoint 在线事实提交折叠与快照切口的原子互斥围栏并实现先 HeadersOnly 读帧头、仅按需读尾部未快照业务正文的两阶段冷启动恢复；将 runtime/task/approval 持久化事实与检查点快照统一对齐至单作用域并支持前置治理待审标记幂等建单 | 01-factstore-and-search-purity#01.101 | 03-three-hooks-modules-and-zero-compat-config、04-isomorphic-agent-and-subagent-endpoint、05-zero-compat-assembly-and-host-closure | runtime/checkpoint.Consumer / Consumer.CheckpointScope / Consumer.RestoreScope / runtime/task/approval.ApprovalManager | 禁止保留未接线的死锁 Fence 孤岛或失真注释、禁止 RestoreScope 无条件全扫已快照覆盖的历史大正文、禁止会话审批单跨 Framework 与 Session 双作用域分裂存储 |
| 03-three-hooks-modules-and-zero-compat-config | 在 api/plugin 增设轻量可选模块诊断与运行时宿主回调端口；打通 governance action: hold 与 approval 的协同建单（无审批器时 fail-closed）；在 meditation.Module 内闭环驱动 Reflection 循环并将放电/水位推进落为链上可重放事实；使 rl.Module 完全经三挂点自包含采集轨迹并自报诊断 | 01-factstore-and-search-purity#01.101、02-checkpoint-fence-and-approval-scope#02.201、02-checkpoint-fence-and-approval-scope#02.202、04-isomorphic-agent-and-subagent-endpoint#04.401、04-isomorphic-agent-and-subagent-endpoint#04.402 | 05-zero-compat-assembly-and-host-closure | api/plugin.Module / api/plugin.Flow / features/evolution/governance.NewModule / features/evolution/meditation.NewModule / features/rl.Module | 禁止在 governance 中硬引用 ApprovalManager 具体指针、禁止 meditation 仅内存放电导致崩溃重放重复反思、禁止 rl 模块继续依赖 Loop.SetCapture 内核专口 |
| 04-isomorphic-agent-and-subagent-endpoint | 修复 runtime/agent.Loop 在动态/声明式子 Agent 上的 Flow 治理继承、全事实单次规范事件体 FactObserver 观测、尾部动态 RoleSystem 组装、Loop.observed 有界窗口与有界停机排空；物理剪除 tool/subagent 中未接线的多轮 continuation 续接表与独立 capture 封口孤岛，并修复 assembly 工具装配对声明式子 Agent exec/mcp_* 工具的静默剥离与提示词吞错 | 01-factstore-and-search-purity#01.101、01-factstore-and-search-purity#01.102、02-checkpoint-fence-and-approval-scope#02.201、02-checkpoint-fence-and-approval-scope#02.202 | 03-three-hooks-modules-and-zero-compat-config、05-zero-compat-assembly-and-host-closure | runtime/agent.NewLoop / runtime/agent.NewDelegator / tool/subagent.NewTool / tool/subagent.NewTarget | 禁止保留未接线的 continuationTable 或 subagent 独立轨迹封口包装器、禁止在 assemblyOf 中剥离目标子 Agent 显式声明的 exec 或 mcp_* 工具、禁止动态子 Agent 因空 Flow 跳过治理或跳过 FactObserver |
| 05-zero-compat-assembly-and-host-closure | 清零 api/config 与 assembly 旧特性专属配置节兼容糖、Loop.SetCapture 内核录制专口、组合根具体插件指针强转及 DiagnosticReport 特性专属槽位；收口 Run.Close 真排空、同步任务通知回流、SetDeliveryPending 接线与全活跃作用域检查点；将 golden/runtime 守卫表例外全部清零并迁移 examples/wechat-bot 双 YAML 与架构文档至终态 | 01-factstore-and-search-purity#01.102、02-checkpoint-fence-and-approval-scope#02.201、02-checkpoint-fence-and-approval-scope#02.202、03-three-hooks-modules-and-zero-compat-config#03.301、03-three-hooks-modules-and-zero-compat-config#03.302、04-isomorphic-agent-and-subagent-endpoint#04.401、04-isomorphic-agent-and-subagent-endpoint#04.402 | 无 | api/config.DecodeStrict / assembly.Boot / assembly.Assemble / (*assembly.Run).Diagnostics / (*assembly.Run).Close / cli.Main | 禁止在 api/config 或 host_document.go 保留任何特性专属配置节语法糖、禁止在 assembly 保留任何具体插件类型断言或特定特性诊断结构体、禁止 Run.Close 在 StopResidentsWithin 后调用强制无界 Stop() |

## D3 波次表

| 波次 | 工作项 | 并发与合单依据 | 解锁前置 |
|---|---|---|---|
| W1 | 01-factstore-and-search-purity#01.101 | 拓扑波次自动推导与触碰集合单 | S5 主动审阅 --ack 签字与首日红在档 |
| W2 | 01-factstore-and-search-purity#01.102 ∥ 02-checkpoint-fence-and-approval-scope#02.201 ∥ 02-checkpoint-fence-and-approval-scope#02.202 | 拓扑波次自动推导与触碰集合单 | W1 前置叶完成落账 |
| W3 | 04-isomorphic-agent-and-subagent-endpoint#04.401 | 拓扑波次自动推导与触碰集合单 | W2 前置叶完成落账 |
| W4 | 04-isomorphic-agent-and-subagent-endpoint#04.402 | 拓扑波次自动推导与触碰集合单 | W3 前置叶完成落账 |
| W5 | 03-three-hooks-modules-and-zero-compat-config#03.301 | 拓扑波次自动推导与触碰集合单 | W4 前置叶完成落账 |
| W6 | 03-three-hooks-modules-and-zero-compat-config#03.302 | 拓扑波次自动推导与触碰集合单 | W5 前置叶完成落账 |
| W7 | 05-zero-compat-assembly-and-host-closure#05.501 | 拓扑波次自动推导与触碰集合单 | W6 前置叶完成落账 |
| W8 | 05-zero-compat-assembly-and-host-closure#05.502 | 拓扑波次自动推导与触碰集合单 | W7 前置叶完成落账 |

## D4 合并规则

### 叶级精确写面

- `01-factstore-and-search-purity#01.101`：`memory/ledger`
- `01-factstore-and-search-purity#01.102`：`memory/search`, `memory/replay`
- `02-checkpoint-fence-and-approval-scope#02.201`：`runtime/checkpoint`
- `02-checkpoint-fence-and-approval-scope#02.202`：`runtime/task/approval`
- `03-three-hooks-modules-and-zero-compat-config#03.301`：`api/plugin`, `features/evolution/governance`, `features/telemetry`
- `03-three-hooks-modules-and-zero-compat-config#03.302`：`features/evolution/meditation`, `features/rl`
- `04-isomorphic-agent-and-subagent-endpoint#04.401`：`runtime/agent`, `runtime/compress`
- `04-isomorphic-agent-and-subagent-endpoint#04.402`：`tool/subagent`, `assembly/tools.go`, `assembly/subagent_tools_endpoint_test.go`
- `05-zero-compat-assembly-and-host-closure#05.501`：`api/config`, `features/rl`, `runtime/agent`, `assembly`, `cli`, `examples/contract/runtime_agent`, `golden/runtime/durable_truth.json`, `tests/integration`
- `05-zero-compat-assembly-and-host-closure#05.502`：`assembly/endpoint_gates_test.go`, `tests/integration/acceptance`, `golden/runtime`, `scripts/gates`, `examples/wechat-bot`, `examples/cli-host`, `docs`, `README.md`

### 架构禁止依赖边

- 禁止依赖边 `tool_subagent -> features_rl`：子 Agent 工具层严禁反向依赖或感知特定可选特性包
- 禁止依赖边 `runtime_agent -> features_rl`：回合执行核严禁导入或定制任何特定可选特性包
- 禁止依赖边 `runtime_agent -> features_meditation`：回合执行核严禁出现冥想演化特性分支
- 禁止依赖边 `features_governance -> runtime_approval`：治理策略通过标准 CallPayload 元数据与 Verdict 在三挂点链上同审批模块正交协同，禁止硬指针耦合
- 禁止依赖边 `api_config -> assembly`：静态配置声明包严禁反向依赖组合根

## D5 三级验收

- 一级直译症状锚：`go test ./tests/integration/host -run '^(TestSymptomSubagentIsomorphicToolsAndObservation|TestSymptomCheckpointAtomicCutAndApprovalNoResurrection|TestSymptomThreeHooksHoldTicketAndZeroCompatAssembly|TestSymptomGracefulCloseDrainsWithoutAbortingOrHanging)$' -count=1 -v`（首日红日志 `acceptance/red/C10.txt`）
- 域级规格验收：各域 `specs/*/spec.md` 场景与 `acceptance/claims.tsv` 双向闭合
- 叶级三锚验收：每叶绑定正锚、负锚与非测试消费者锚并经 `leaf done` 落账

## 约束

- [C1] (MUST, witness=test) 单层 FactStore 封存 history.log 零静默截断、ReadSlice 强制帧级校验与冷 Scope 索引有界驻留：当 打开含短尾或全零尾块的已归档 history.log、打开中部帧长膨胀越界的 active.log、经 ReadSlice 读取损坏帧字节以及在有界容量下遍历大量休眠 Scope，则 history.log 与中部帧长损坏一律具名返回 ErrArchiveCorrupt 且零字节截断，ReadSlice 校验所属帧 CRC32C 与 PayloadSHA256 拒绝脏字节穿透，冷休眠 Scope 帧头索引按上限淘汰且再次访问无损重装
- [C2] (MUST, witness=test) StoreSearcher 双段 SLRU 向量缓存冷 protected 降级淘汰、深翻页动态召回与预算溢出钳制：当 在向量缓存填满后切换会话或时间窗工作集进行多轮检索、发起 Limit > 20 或深游标翻页检索、以及传入超大分页 Limit 与超大重放 Token 预算，则 冷 protected 向量随新热候选晋升正常降级淘汰而不锁死 99.9% 容量，深翻页与 Limit > 20 不被硬常数 20 截断，极大 Limit 与极大预算安全钳制零 panic 零静默空返
- [C3] (MUST, witness=test) runtime/checkpoint 在线提交与快照切口原子写围栏及冷启动先帧头后尾部正文按需恢复：当 多线程高并发交错执行事实提交折叠与 CheckpointScope 快照落盘后重启恢复，并对全部消费者已被最新检查点覆盖的休眠会话执行 RestoreScope，则 每个检查点的 CutSeq 与全体消费者快照状态 100% 原子对齐（零丢事实、零重复折叠、零跨消费者撕裂），且已覆盖休眠会话在冷启动期间对业务事实正文执行零磁盘读取
- [C4] (MUST, witness=test) ApprovalManager 会话单作用域事实/快照对齐防复活与前置治理待审标记幂等建单：当 在会话写过含 pending 审批单的检查点后执行 Decide(denied/approved) 并直接崩溃重启，或前置 CallHook 在 CallPayload.Meta 注入待审意图流经 ApprovalManager.PreCall，则 会话审批请求与裁决事实统一落入同一 Session(addr) 作用域，重启后已拒绝或已批准请求绝不逆转复活回 pending，且前置待审意图在 PreCall 幂等生成可裁决审批单并返回携带真实 ref 的 VerdictHold
- [C5] (MUST, witness=test) governance hold 委托 approval 协同建单（无审批器时 fail-closed）与 api/plugin 模块可选诊断契约：当 governance 风险规则配置 action: hold 并分别在挂载与未挂载 approval 模块的管线中拦截高危工具调用，且通过 Flow 读取各选装模块自报诊断读数，则 挂载 approval 时调用被挂起且审批账本真实生成对应待批请求（批准后可放行），未挂载 approval 时 fail-closed 转为 VerdictDeny 拒绝无单死锁，且 Flow 按注册模块聚合只读诊断快照
- [C6] (MUST, witness=test) meditation.Module 闭环启动 Reflection 链上可重放状态机，且 rl.Module 纯三挂点自包含采集：当 经 meditation.Module.Build 挂载冥想模块注入外部事件触发反思并在未写新检查点时模拟崩溃重放日志，同时在零 Loop.SetCapture 专口下经 rl.Module 的 RequestHook/FactObserver/Close 采集主子回合轨迹，则 meditation 真实点火驱动反思注入并将放电与水位推进记入链上可重放事实使崩溃重放不重复反思同一批历史，rl 模块仅凭标准三挂点完整落盘并封口轨迹且自报模块诊断读数
- [C7] (MUST, witness=test) Loop 主/子同构 Flow 治理继承、全事实单次规范事件体 FactObserver、尾部动态 RoleSystem 与有界排空：当 驱动主 Agent、声明式子 Agent 与动态子 Agent 执行回合与压缩事实观测，并在存在慢速回合与卡死底层流时调用有界停机排空，则 主/子 Agent 均按实例级 Flow 执行治理并对全部落盘事实以 DecodeEventBody 兼容的规范事件体精确触发一次 FactObserver（零 compress ErrEventBody 损失且 Loop.observed 有界），子 Agent 共享尾部动态 RoleSystem，且有界排空在预算内不提前腰斩、超时按预算返回不死等
- [C8] (MUST-NOT, witness=test) 物理剪除 tool/subagent 多轮 continuation 孤岛与独立 capture，恢复声明式子 Agent exec/mcp_* 完整工具面：当 审计 tool/subagent 源码与符号面，并经 assembly 工具构建器装配显式声明了 exec、mcp_call、mcp_discover 与提示词文件的声明式子 Agent 及动态子 Agent，则 tool/subagent 包内不存在未接线的 continuationTable 或私自封口共享 sink 的 capture 包装器，Builder.Bind 不注入遮蔽治理的空 Flow，声明式子 Agent 完整获得 exec/mcp_call/mcp_discover 工具与非吞错提示词绑定，且委派协程受生命周期管控无悬挂写入
- [C9] (MUST-NOT, witness=test) 清零 api/config 与 assembly 专属配置节兼容糖、Loop.SetCapture 专口、具象强转及特化诊断字段，兑现 Run.Close 真排空：当 向 DecodeStrict 与 assembly.Boot 传入旧 meditation/governance/telemetry/storage 专属配置节，审计 assembly 具象强转与 DiagnosticReport 结构，并在并发回合与后台委派下调用 Run.Close，则 一切旧特性专属配置节在建目录前即具名拒绝，Loop.SetCapture、openTrajectoryCapture 与 *delivery.Consumer 强转清零，DiagnosticReport 通过通用 Modules 表返回模块自报读数，Run.Close 接通 SetDeliveryPending、同步确认回流并在预算内真排空且落盘 Framework 与活跃会话检查点
- [C10] (MUST, witness=test) 五域首日直译症状总锚端到端全绿、golden/runtime 四大守卫全表零例外与双示例宿主纯 plugins 对齐：当 运行 4 条变更级首日直译症状总锚用例、加载迁移后的 examples/wechat-bot 双 YAML 配置与包内测试并执行全量架构与三挂点机械守卫，则 4 条首日直译症状锚在不修改签字锁定 AST 的前提下由红转绿，golden/runtime/architecture.json 将 tool/subagent→features/rl 与 features/evolution/governance→runtime/task/approval 移入 forbidden 并清理残留 Builder.Capture 描述，golden/runtime/schema_allowlist.json 等四大守卫表实现全表零例外且 scenarios.json 全部锚点符号 100% 真实在场，examples/wechat-bot（含双 YAML 与包内测试内联配置）与 examples/cli-host 及架构文档同步闭合
