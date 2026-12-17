# Design: kernel-nirvana-and-uniform-contracts

## D1 症状与修法

| 症状编号 | 用户原话 | 修法路径 | 承载叶 |
|---|---|---|---|
| S1 | 现在越叠越重，有点失控了。我们的核心应该是小而精美的，这个框架不是为了在一切场景下都能安然无恙，应当有所接受，也不及希望于能解决一切问题。只要遇上问题时，能保持充分的开放性就够了；007本身诞生时间也比较晚，可能没有充分理解项目设计就草率升级了 | ADR-01: 物理移除旧 openspec/specs（163 份）、7 个滞留 changes 与旧 archive、除 docs/adr 外的 docs/*（wiki/api/demos/notes/散文）、根 GLOSSARY.md/README.en.md/CONTRIBUTING.md/CHANGELOG.md、27 份生产 skeleton_assert.go 及 1712 行契约索引注释；下线 check_doc_budget/check_doc_links/check_spec_hygiene/gen_godoc/check_concept_budget 与 comment_policy 文档锚强锁；新增 docs/adr/0008-static-assembly-and-uniform-contracts.md 与百行内极简根 README.md。；ADR-02: 物理移除 runtime/state/{genregistry,publish,retire,lease,baseline}.go、features/evolution 根包在线发布门、features/rl/{lease_model,lease_observer,replacement}.go、tool/exec/tmux_generation.go、api/event/{config_change,model_replacement}.go、assembly/{host_reload,commit,prepare}.go 及 /reload 端点；Bindings 在启动期一次性构建只读生效，配置变更统一走进程级优雅排空重启。；ADR-04: 删除将单条事件拆为 5 类 KV 键的 FileSegmentStore 与 kvOriginalStore 套娃及 3 个零生产调用死结构（RetentionWindows/按行 ReadSegment/BlobCount）；直接基于每 Scope 活动日志加历史日志的单层紧凑帧格式（内联 CRC32C、Seq、Timestamp、Kind、ID、SHA256、Summary、BodySpan）原生兑现排他写锁、O(1) 幂等/冲突判重与 SHA256 重验、ReadSlice 字节直读、Scope 帧头过滤零正文白读、切卷目录 fsync 与中部损坏零截断、以及类型化状态同屏障批写；StoreSearcher 单次解码并采用扫描抗抖动向量缓存。；ADR-06: 将 delivery、compress、approval/query、telemetry、governance、meditation（水位并入统一 Consumer，物理移除 anchors.json 旁路）、features/rl（含 sample 与 bench/*）全部改造为标准 Module/Hook/Consumer 选装件；移除 assembly 中的 41 方法匿名接口、29 方法回调袋、syncDeliveryMirror 双写镜像、进程全局 skillLoads、fileFixer 内存回退与 4 个匿名嵌入塞装结构体，对齐 cli 与 examples/{cli-host,wechat-bot}。 | `01-debt-purge-and-hotreload-removal#01.101`, `01-debt-purge-and-hotreload-removal#01.102`, `03-single-layer-factstore-and-search#03.301`, `03-single-layer-factstore-and-search#03.302`, `05-core-and-feature-modules-reassembly#05.501`, `06-thin-assembly-and-hosts-closure#06.601`, `06-thin-assembly-and-hosts-closure#06.602`, `06-thin-assembly-and-hosts-closure#06.603` |
| S2 | 统一度量衡，现在的接口样式太多了，也不利于拓展和组合；所有的非核心职责都可以通过三个挂点拓展出来的特性，甚至核心职责也可以是 | ADR-03: 将核心接口收敛为四把标准卡尺：① api/durable.FactStore 单一作用域事实存储契约；② api/plugin 同构阶段处理器（RequestHook/CallHook/DeliveryHook 共享 PreHook 签名与单一 Verdict{Allow,Hold,Deny} 短路组合，FactObserver 承载 PostHook）与参数化 Module/Bundle 注册契约；③ api/config.PluginMount 参数化插件挂载声明；④ runtime/checkpoint.StatefulConsumer 按 (consumer, scope) 独立单一水位与显式空态整块替换恢复协议（彻底删除 fallbackSlices 与双层叠加）。；ADR-04: 删除将单条事件拆为 5 类 KV 键的 FileSegmentStore 与 kvOriginalStore 套娃及 3 个零生产调用死结构（RetentionWindows/按行 ReadSegment/BlobCount）；直接基于每 Scope 活动日志加历史日志的单层紧凑帧格式（内联 CRC32C、Seq、Timestamp、Kind、ID、SHA256、Summary、BodySpan）原生兑现排他写锁、O(1) 幂等/冲突判重与 SHA256 重验、ReadSlice 字节直读、Scope 帧头过滤零正文白读、切卷目录 fsync 与中部损坏零截断、以及类型化状态同屏障批写；StoreSearcher 单次解码并采用扫描抗抖动向量缓存。；ADR-05: 将工具调用的 PreHook[Call]（转换+治理/审批 Verdict 裁决）与结果事实落盘直接内聚进 runtime/agent.Loop.dispatch，消除外围 task.Wrap 漏包风险、子 Agent 输入双重 After pass、尾部动态上下文分裂与 Backflow 失败内存推进；擦净 7 个 tool/*（保留 tool/spec），薄化 tool/subagent 并物理切断 tool/subagent -> features/rl 反向导入。；ADR-06: 将 delivery、compress、approval/query、telemetry、governance、meditation（水位并入统一 Consumer，物理移除 anchors.json 旁路）、features/rl（含 sample 与 bench/*）全部改造为标准 Module/Hook/Consumer 选装件；移除 assembly 中的 41 方法匿名接口、29 方法回调袋、syncDeliveryMirror 双写镜像、进程全局 skillLoads、fileFixer 内存回退与 4 个匿名嵌入塞装结构体，对齐 cli 与 examples/{cli-host,wechat-bot}。 | `02-uniform-core-contracts#02.201`, `02-uniform-core-contracts#02.202`, `03-single-layer-factstore-and-search#03.301`, `03-single-layer-factstore-and-search#03.302`, `04-isomorphic-agent-and-tools#04.401`, `04-isomorphic-agent-and-tools#04.402`, `05-core-and-feature-modules-reassembly#05.501`, `05-core-and-feature-modules-reassembly#05.502`, `05-core-and-feature-modules-reassembly#05.503`, `06-thin-assembly-and-hosts-closure#06.601`, `06-thin-assembly-and-hosts-closure#06.603` |
| S3 | 抛弃所有的非ADR文档，这些不是资产，可能是负债 | ADR-01: 物理移除旧 openspec/specs（163 份）、7 个滞留 changes 与旧 archive、除 docs/adr 外的 docs/*（wiki/api/demos/notes/散文）、根 GLOSSARY.md/README.en.md/CONTRIBUTING.md/CHANGELOG.md、27 份生产 skeleton_assert.go 及 1712 行契约索引注释；下线 check_doc_budget/check_doc_links/check_spec_hygiene/gen_godoc/check_concept_budget 与 comment_policy 文档锚强锁；新增 docs/adr/0008-static-assembly-and-uniform-contracts.md 与百行内极简根 README.md。；ADR-06: 将 delivery、compress、approval/query、telemetry、governance、meditation（水位并入统一 Consumer，物理移除 anchors.json 旁路）、features/rl（含 sample 与 bench/*）全部改造为标准 Module/Hook/Consumer 选装件；移除 assembly 中的 41 方法匿名接口、29 方法回调袋、syncDeliveryMirror 双写镜像、进程全局 skillLoads、fileFixer 内存回退与 4 个匿名嵌入塞装结构体，对齐 cli 与 examples/{cli-host,wechat-bot}。 | `01-debt-purge-and-hotreload-removal#01.101`, `06-thin-assembly-and-hosts-closure#06.602`, `06-thin-assembly-and-hosts-closure#06.603` |
| S4 | 用最激进的办法，先全部剥离保留核心，擦干净核心接口，再选着一件件重新装上；tool/spec 这个保留，作为agent可用工具；可以抛弃所有历史，我们涅槃重生 | ADR-01: 物理移除旧 openspec/specs（163 份）、7 个滞留 changes 与旧 archive、除 docs/adr 外的 docs/*（wiki/api/demos/notes/散文）、根 GLOSSARY.md/README.en.md/CONTRIBUTING.md/CHANGELOG.md、27 份生产 skeleton_assert.go 及 1712 行契约索引注释；下线 check_doc_budget/check_doc_links/check_spec_hygiene/gen_godoc/check_concept_budget 与 comment_policy 文档锚强锁；新增 docs/adr/0008-static-assembly-and-uniform-contracts.md 与百行内极简根 README.md。；ADR-02: 物理移除 runtime/state/{genregistry,publish,retire,lease,baseline}.go、features/evolution 根包在线发布门、features/rl/{lease_model,lease_observer,replacement}.go、tool/exec/tmux_generation.go、api/event/{config_change,model_replacement}.go、assembly/{host_reload,commit,prepare}.go 及 /reload 端点；Bindings 在启动期一次性构建只读生效，配置变更统一走进程级优雅排空重启。；ADR-03: 将核心接口收敛为四把标准卡尺：① api/durable.FactStore 单一作用域事实存储契约；② api/plugin 同构阶段处理器（RequestHook/CallHook/DeliveryHook 共享 PreHook 签名与单一 Verdict{Allow,Hold,Deny} 短路组合，FactObserver 承载 PostHook）与参数化 Module/Bundle 注册契约；③ api/config.PluginMount 参数化插件挂载声明；④ runtime/checkpoint.StatefulConsumer 按 (consumer, scope) 独立单一水位与显式空态整块替换恢复协议（彻底删除 fallbackSlices 与双层叠加）。；ADR-04: 删除将单条事件拆为 5 类 KV 键的 FileSegmentStore 与 kvOriginalStore 套娃及 3 个零生产调用死结构（RetentionWindows/按行 ReadSegment/BlobCount）；直接基于每 Scope 活动日志加历史日志的单层紧凑帧格式（内联 CRC32C、Seq、Timestamp、Kind、ID、SHA256、Summary、BodySpan）原生兑现排他写锁、O(1) 幂等/冲突判重与 SHA256 重验、ReadSlice 字节直读、Scope 帧头过滤零正文白读、切卷目录 fsync 与中部损坏零截断、以及类型化状态同屏障批写；StoreSearcher 单次解码并采用扫描抗抖动向量缓存。；ADR-05: 将工具调用的 PreHook[Call]（转换+治理/审批 Verdict 裁决）与结果事实落盘直接内聚进 runtime/agent.Loop.dispatch，消除外围 task.Wrap 漏包风险、子 Agent 输入双重 After pass、尾部动态上下文分裂与 Backflow 失败内存推进；擦净 7 个 tool/*（保留 tool/spec），薄化 tool/subagent 并物理切断 tool/subagent -> features/rl 反向导入。；ADR-06: 将 delivery、compress、approval/query、telemetry、governance、meditation（水位并入统一 Consumer，物理移除 anchors.json 旁路）、features/rl（含 sample 与 bench/*）全部改造为标准 Module/Hook/Consumer 选装件；移除 assembly 中的 41 方法匿名接口、29 方法回调袋、syncDeliveryMirror 双写镜像、进程全局 skillLoads、fileFixer 内存回退与 4 个匿名嵌入塞装结构体，对齐 cli 与 examples/{cli-host,wechat-bot}。 | `01-debt-purge-and-hotreload-removal#01.101`, `01-debt-purge-and-hotreload-removal#01.102`, `02-uniform-core-contracts#02.201`, `02-uniform-core-contracts#02.202`, `03-single-layer-factstore-and-search#03.301`, `04-isomorphic-agent-and-tools#04.401`, `04-isomorphic-agent-and-tools#04.402`, `05-core-and-feature-modules-reassembly#05.501`, `05-core-and-feature-modules-reassembly#05.502`, `05-core-and-feature-modules-reassembly#05.503`, `06-thin-assembly-and-hosts-closure#06.601`, `06-thin-assembly-and-hosts-closure#06.602`, `06-thin-assembly-and-hosts-closure#06.603` |

## ADR 架构决策记录

### ADR-01：抛弃全部非 ADR 负债文档、文档/形状棘轮锁链与生产内嵌 skeleton_assert.go，立 ADR-0008（高风险）

- **决策**：物理移除旧 openspec/specs（163 份）、7 个滞留 changes 与旧 archive、除 docs/adr 外的 docs/*（wiki/api/demos/notes/散文）、根 GLOSSARY.md/README.en.md/CONTRIBUTING.md/CHANGELOG.md、27 份生产 skeleton_assert.go 及 1712 行契约索引注释；下线 check_doc_budget/check_doc_links/check_spec_hygiene/gen_godoc/check_concept_budget 与 comment_policy 文档锚强锁；新增 docs/adr/0008-static-assembly-and-uniform-contracts.md 与百行内极简根 README.md。
- **否决备选方案**：保留 163 份旧主规格与 Wiki 树并逐篇手工修补冲突段落（否决理由：非 ADR 文档已异化为互相打架的沉积负债，继续维护会持续干扰预期并维持注释锚死锁）
- **权衡**：舍弃历史积压散文与静态形状计数棘轮，彻底解除代码演进与过期文档之间的双向死锁，仅保留 ADR 思想真源、单向分层与三挂点行为守卫。
- **承载叶**：`01-debt-purge-and-hotreload-removal#01.101`

### ADR-02：废止 ADR-0007 运行期多代热更垂直柱与在线发布审批门，退回 ADR-0004 纯静态不可变绑定（高风险）

- **决策**：物理移除 runtime/state/{genregistry,publish,retire,lease,baseline}.go、features/evolution 根包在线发布门、features/rl/{lease_model,lease_observer,replacement}.go、tool/exec/tmux_generation.go、api/event/{config_change,model_replacement}.go、assembly/{host_reload,commit,prepare}.go 及 /reload 端点；Bindings 在启动期一次性构建只读生效，配置变更统一走进程级优雅排空重启。
- **否决备选方案**：保留 GenRegistry 仅修复热更期间的全局 skillLoads 与策略指针竞态（否决理由：违背最小内核原则，为低频在线重配置维持五套代际状态机与模型租约桥得不偿失）
- **权衡**：配置修改需通过外部进程排空重启生效，但一举削去纵贯 5 域的 7500+ 行热更状态机并根治热更候选期全局状态污染与模型解析断裂。
- **承载叶**：`01-debt-purge-and-hotreload-removal#01.102`

### ADR-03：统一度量衡——四大正交可组合核心契约（FactStore / PreHook+PostHook+Verdict / Consumer / Module）（高风险）

- **决策**：将核心接口收敛为四把标准卡尺：① api/durable.FactStore 单一作用域事实存储契约；② api/plugin 同构阶段处理器（RequestHook/CallHook/DeliveryHook 共享 PreHook 签名与单一 Verdict{Allow,Hold,Deny} 短路组合，FactObserver 承载 PostHook）与参数化 Module/Bundle 注册契约；③ api/config.PluginMount 参数化插件挂载声明；④ runtime/checkpoint.StatefulConsumer 按 (consumer, scope) 独立单一水位与显式空态整块替换恢复协议（彻底删除 fallbackSlices 与双层叠加）。
- **否决备选方案**：维持现有 76 个导出接口仅通过包装适配器修补空切片复活缺陷（否决理由：碎片接口样式依旧阻碍扩展与代数化组合，无法消除内置特权双轨）
- **权衡**：一次性破坏旧碎片接口签名，但消除 3 套裁决枚举、8 种插件返回方言与 7 套特权恢复分支，使任意内置或外部特性均可像管道中间件一样自由串联组合。
- **承载叶**：`02-uniform-core-contracts#02.201`, `02-uniform-core-contracts#02.202`

### ADR-04：剥除 SegmentStore+kvOriginalStore 多键套娃，落地 6 角色零有损单层帧日志 FactStore 与抗抖动检索（高风险）

- **决策**：删除将单条事件拆为 5 类 KV 键的 FileSegmentStore 与 kvOriginalStore 套娃及 3 个零生产调用死结构（RetentionWindows/按行 ReadSegment/BlobCount）；直接基于每 Scope 活动日志加历史日志的单层紧凑帧格式（内联 CRC32C、Seq、Timestamp、Kind、ID、SHA256、Summary、BodySpan）原生兑现排他写锁、O(1) 幂等/冲突判重与 SHA256 重验、ReadSlice 字节直读、Scope 帧头过滤零正文白读、切卷目录 fsync 与中部损坏零截断、以及类型化状态同屏障批写；StoreSearcher 单次解码并采用扫描抗抖动向量缓存。
- **否决备选方案**：在现有 journalKV + FileSegmentStore + kvOriginalStore 双层套娃外再包一层 FactStore 外壳（否决理由：保留 1.1 万行双层锁与多键编码负债，无法从结构上根除多键放大与双重缓存）
- **权衡**：放弃旧本地 journal 多键磁盘目录二进制兼容（以 ErrJournalLegacyLayout 具名拒绝），换取读写零套娃放大、有界常驻内存与 6 项生产能力 100% 无损继承。
- **承载叶**：`03-single-layer-factstore-and-search#03.301`, `03-single-layer-factstore-and-search#03.302`

### ADR-05：工具治理与结果落盘收归 runtime/agent.Loop.dispatch 内核，主子全工具面真同构并保留 tool/spec（高风险）

- **决策**：将工具调用的 PreHook[Call]（转换+治理/审批 Verdict 裁决）与结果事实落盘直接内聚进 runtime/agent.Loop.dispatch，消除外围 task.Wrap 漏包风险、子 Agent 输入双重 After pass、尾部动态上下文分裂与 Backflow 失败内存推进；擦净 7 个 tool/*（保留 tool/spec），薄化 tool/subagent 并物理切断 tool/subagent -> features/rl 反向导入。
- **否决备选方案**：继续留在 assembly 外围手工给 subagent.Builder.bindFaces 补包一层 task.Wrap（否决理由：治理安全性仍依赖外围装配者不漏包，未来新增工具来源仍会重演绕过漏洞）
- **权衡**：重构 runtime/agent 工具派发与委派绑定入口，从构造上杜绝子 Agent MCP/skill_load 逃逸治理与跨层反向依赖。
- **承载叶**：`04-isomorphic-agent-and-tools#04.401`, `04-isomorphic-agent-and-tools#04.402`

### ADR-06：全量工作模块按四大标准契约平权选装，坍缩 assembly 为极薄静态组合根（常规）

- **决策**：将 delivery、compress、approval/query、telemetry、governance、meditation（水位并入统一 Consumer，物理移除 anchors.json 旁路）、features/rl（含 sample 与 bench/*）全部改造为标准 Module/Hook/Consumer 选装件；移除 assembly 中的 41 方法匿名接口、29 方法回调袋、syncDeliveryMirror 双写镜像、进程全局 skillLoads、fileFixer 内存回退与 4 个匿名嵌入塞装结构体，对齐 cli 与 examples/{cli-host,wechat-bot}。
- **否决备选方案**：在 assembly 中保留旧镜像与回调适配层，仅对新增特性启用 Module 注册表（否决理由：内置职责继续享有私有后门，无法验证核心挂点契约的自足性与组合完备性）
- **权衡**：单次变更全量对齐所有保留模块与双宿主示例，彻底不留新旧接口并存双轨尾巴。
- **承载叶**：`05-core-and-feature-modules-reassembly#05.501`, `05-core-and-feature-modules-reassembly#05.502`, `05-core-and-feature-modules-reassembly#05.503`, `06-thin-assembly-and-hosts-closure#06.601`, `06-thin-assembly-and-hosts-closure#06.602`, `06-thin-assembly-and-hosts-closure#06.603`

## 架构组件端口与状态主权增量

- **strict_edges**：关闭

### 模块与端口增量

| 模块 (Op) | 路径前缀 | 端口 (Op / Breaking) | 签名 | 公开符号 | 承载叶 |
|---|---|---|---|---|---|
| `api_durable` (`~ modify`) | `api/durable` | `UniformFactStorePort` (`~ modify`, BREAKING) | Scope / FactRecord / FactStore | `Scope`, `FactRecord`, `FactStore` | `02-uniform-core-contracts#02.201` |
| `api_plugin` (`~ modify`) | `api/plugin` | `UniformPipelineAndModulePort` (`~ modify`, BREAKING) | Verdict / Module / Bundle / Pipeline / NewFlow | `Verdict`, `Module`, `Bundle`, `Pipeline`, `NewFlow` | `02-uniform-core-contracts#02.201` |
| `api_config` (`~ modify`) | `api/config` | `StaticConfigAndPluginMount` (`~ modify`, BREAKING) | AgentSpec / PluginMount / DecodeStrict | `AgentSpec`, `PluginMount`, `DecodeStrict` | `02-uniform-core-contracts#02.201` |
| `api_event` (`~ modify`) | `api/event` | `CoreEventEnvelope` (`~ modify`, BREAKING) | Event / EventID / Address | `Event`, `EventID`, `Address` | `01-debt-purge-and-hotreload-removal#01.102`, `02-uniform-core-contracts#02.201` |
| `runtime_checkpoint` (`~ modify`) | `runtime/checkpoint` | `UniformStatefulConsumerCoordinator` (`~ modify`, BREAKING) | Consumer / StatefulConsumer | `Consumer`, `StatefulConsumer` | `02-uniform-core-contracts#02.202` |
| `memory_ledger` (`~ modify`) | `memory/ledger` | `SingleLayerFactStoreEngine` (`~ modify`, BREAKING) | OpenFactStore / OpenTier | `OpenFactStore`, `OpenTier` | `03-single-layer-factstore-and-search#03.301` |
| `memory_search` (`~ modify`) | `memory/search` | `ScanResistantStoreSearcher` (`~ modify`, compat) | StoreSearcher / NewStoreSearcher | `StoreSearcher`, `NewStoreSearcher` | `03-single-layer-factstore-and-search#03.302` |
| `runtime_state` (`~ modify`) | `runtime/state` | `StaticImmutableBindings` (`~ modify`, BREAKING) | Bindings / NewBindings | `Bindings`, `NewBindings` | `01-debt-purge-and-hotreload-removal#01.102`, `04-isomorphic-agent-and-tools#04.401` |
| `runtime_agent` (`~ modify`) | `runtime/agent` | `IsomorphicDispatchLoop` (`~ modify`, BREAKING) | Loop / NewLoop | `Loop`, `NewLoop` | `04-isomorphic-agent-and-tools#04.401` |
| `tool_subagent` (`~ modify`) | `tool/subagent` | `ThinSubagentTool` (`~ modify`, BREAKING) | Builder / NewTool | `Builder`, `NewTool` | `04-isomorphic-agent-and-tools#04.402` |
| `tool_spec` (`keep`) | `tool/spec` | `OpenSpecAgentTool` (`keep`, compat) | NewTool | `NewTool` | - |
| `runtime_delivery` (`~ modify`) | `runtime/delivery` | `DeliveryConsumerModule` (`~ modify`, BREAKING) | NewHost / ExecuteObligation | `NewHost`, `ExecuteObligation` | `05-core-and-feature-modules-reassembly#05.501` |
| `runtime_compress` (`~ modify`) | `runtime/compress` | `CompressConsumerModule` (`~ modify`, BREAKING) | NewConsumer / FoldWindow | `NewConsumer`, `FoldWindow` | `05-core-and-feature-modules-reassembly#05.501` |
| `features_governance` (`~ modify`) | `features/evolution/governance` | `GovernanceModule` (`~ modify`, BREAKING) | Policy / Module | `Policy`, `Module` | `05-core-and-feature-modules-reassembly#05.502` |
| `features_meditation` (`~ modify`) | `features/evolution/meditation` | `MeditationModule` (`~ modify`, BREAKING) | NewReflection / Module | `NewReflection`, `Module` | `05-core-and-feature-modules-reassembly#05.502` |
| `features_telemetry` (`~ modify`) | `features/telemetry` | `TelemetryModule` (`~ modify`, compat) | NewCommitObserver / Module | `NewCommitObserver`, `Module` | `05-core-and-feature-modules-reassembly#05.502` |
| `features_rl` (`~ modify`) | `features/rl` | `RLCaptureModule` (`~ modify`, BREAKING) | Capture / Module | `Capture`, `Module` | `05-core-and-feature-modules-reassembly#05.503` |
| `assembly` (`~ modify`) | `assembly` | `ThinStaticBootRoot` (`~ modify`, BREAKING) | Boot / Assemble | `Boot`, `Assemble` | `06-thin-assembly-and-hosts-closure#06.601`, `06-thin-assembly-and-hosts-closure#06.602`, `06-thin-assembly-and-hosts-closure#06.603` |
| `cli` (`~ modify`) | `cli` | `CLIMain` (`~ modify`, compat) | NewCLI / Main | `NewCLI`, `Main` | `06-thin-assembly-and-hosts-closure#06.602` |

### 依赖边增量

| 依赖边 | Op | 契约 | 理由 | 承载叶 |
|---|---|---|---|---|
| `assembly -> features_evolution` | `- remove` | `旧 ADR-0007 在线代际发布审批门依赖` | 拔除在线热更代际发布门并物理移除 features/evolution 根包 | `01-debt-purge-and-hotreload-removal#01.102` |
| `tool_subagent -> features_rl` | `- remove` | `旧子 Agent 私自包装模型采样反向依赖` | 轨迹采样统一收归 runtime/agent 观察挂点，切断 tool/* -> features/* 反向依赖 | `04-isomorphic-agent-and-tools#04.402` |
| `memory_ledger -> api_durable` | `~ modify` | `单层 FactStore 接口实现` | 单层帧日志引擎直接兑现 6 角色零有损 api/durable.FactStore | `02-uniform-core-contracts#02.201`, `03-single-layer-factstore-and-search#03.301` |
| `runtime_agent -> api_plugin` | `~ modify` | `Loop.dispatch 内聚 PreHook[Call] / PostHook 求值` | 执行内核直接调度统一管线拦截全来源工具调用与事后观测 | `02-uniform-core-contracts#02.201`, `04-isomorphic-agent-and-tools#04.401` |
| `tool_subagent -> runtime_agent` | `~ modify` | `主子全工具面同构委派绑定` | 薄子 Agent 适配器将常规/MCP/skill_load 工具与续轮统一交由同构内核执行 | `04-isomorphic-agent-and-tools#04.402` |
| `runtime_delivery -> runtime_checkpoint` | `~ modify` | `StatefulConsumer 显式空态会话恢复` | 出站交付按 (delivery, session) 单一水位整块替换状态，杜绝旧义务复活 | `02-uniform-core-contracts#02.202`, `05-core-and-feature-modules-reassembly#05.501` |
| `runtime_compress -> runtime_checkpoint` | `~ modify` | `StatefulConsumer 显式空态会话恢复` | 压缩消费者退出 fallbackSlices 特权并走统一会话水位恢复 | `02-uniform-core-contracts#02.202`, `05-core-and-feature-modules-reassembly#05.501` |
| `features_meditation -> api_plugin` | `~ modify` | `参数化 Module 挂载与统一 Consumer 状态持久化` | 冥想模块自解码参数并取消 anchors.json 旁路文件 | `05-core-and-feature-modules-reassembly#05.502` |
| `features_governance -> api_plugin` | `~ modify` | `参数化 Module 挂载与 PreHook[Call] 裁决` | 治理模块经统一 Verdict 短路组合求值，无需 assembly 具体类型特判 | `05-core-and-feature-modules-reassembly#05.502` |
| `features_rl -> api_plugin` | `~ modify` | `参数化观察 Module 挂载` | RL 轨迹采集经统一 Module 挂点接入主子同构回合 | `05-core-and-feature-modules-reassembly#05.503` |
| `assembly -> api_plugin` | `~ modify` | `Module 注册表一次性静态拼装` | 极薄组合根按配置声明从统一注册表实例化并接线全体选装模块 | `06-thin-assembly-and-hosts-closure#06.601` |

### 状态主权表（Authority / Projection）

| 状态ID | 类型 | Op | 载体 | 承载模块 | derived_from | invalidated_by | rebuilt_by | 承载叶 |
|---|---|---|---|---|---|---|---|---|
| `scoped_single_layer_fact_log` | `authority` | `~ modify` | `memory/ledger 每 Scope (framework / session) 单层 CRC32C 活动日志与只追加 history.log（含完整目录树 fsync）` | `memory_ledger` | - | FactStore.Append 原子批写与 RotateToHistory 会话切卷收缩 | OpenFactStore 按 Scope 打开校验活动帧尾并在中部帧损坏时具名报 ErrArchiveCorrupt 零截断 | `03-single-layer-factstore-and-search#03.301` |
| `consumer_scope_watermarks` | `authority` | `~ modify` | `runtime/checkpoint 按 (consumer, scope) 持久化的独立单一水位、显式状态字节（含显式空态）与 RequiredFacts` | `runtime_checkpoint` | - | 有状态消费者在所属 Scope 推进归约并写入新检查点事实 | 启动或按需唤醒 Scope 时装入该 (consumer, scope) 最新显式切片整块替换内存态，并仅回放切点后事实（缺切点则仅对该 Scope 全回放） | `02-uniform-core-contracts#02.202`, `05-core-and-feature-modules-reassembly#05.501`, `05-core-and-feature-modules-reassembly#05.502` |
| `static_immutable_bindings` | `authority` | `~ modify` | `runtime/state.Bindings 启动期一次性静态装配的只读 Agent 绑定与会话级技能加载账本` | `runtime_state` | - | 仅在进程优雅排空关闭时释放（运行期无多代热切换）；会话内 skill_load 仅更新当前实例绑定会话账本 | 进程启动经 assembly.Boot 静态解析配置与 Module 注册表一次性构建 | `01-debt-purge-and-hotreload-removal#01.102`, `04-isomorphic-agent-and-tools#04.401`, `06-thin-assembly-and-hosts-closure#06.601` |
| `factOffsetHeaderIndex` | `projection` | `+ add` | `memory/ledger 单层 FactStore 每已打开 Scope 的帧头偏移与摘要轻量内存索引（无全量正文字节常驻）` | `memory_ledger` | 所属 Scope 磁盘 active.log 与 history.log 中已确认完整帧的紧凑帧头（ID/Seq/Timestamp/Kind/SHA256/Offset/BodyLen/Summary） | FactStore.Append 提交新帧或 RotateToHistory 切卷更新文件偏移时同步增量更新 | 该 Scope 首次被点读或扫描时仅流式解析帧头跳过 Body 字节按需构建，不触碰其他休眠 Scope | `03-single-layer-factstore-and-search#03.301` |
| `scanResistantVectorCache` | `projection` | `~ modify` | `memory/search.StoreSearcher 抗大范围顺序扫描冲刷的有界向量缓存` | `memory_search` | 单层 FactStore 中存活事件的 ID、文本 SHA-256 摘要与容量上限预算 | 事件不存在、文本 SHA-256 变更或按分段受控容量上限淘汰冷项（N>cap 顺序全扫不再将已缓存窗口冲刷至 0% 命中） | Search 锁外单次读取候选文本并按需调用 Embedder.Embed 计算填充 | `03-single-layer-factstore-and-search#03.302` |

## 核心逻辑增量（时序分叉与状态机异常三态）

#### 时序分叉 SEQ-01：四大统一度量衡管线组合与 Loop.dispatch 内核级主子全工具面治理

- **参与者**：assembly、api_plugin、runtime_agent、tool_subagent、features_governance | **等价性**：`合法工具与交付放行语义一致，任何拒绝/挂起/管线错误均在内核层 100% FailClosed 阻断且每条提交事实严格执行一次 PostHook` | **承载叶**：`02-uniform-core-contracts#02.201`, `04-isomorphic-agent-and-tools#04.401`, `04-isomorphic-agent-and-tools#04.402`, `05-core-and-feature-modules-reassembly#05.502`, `06-thin-assembly-and-hosts-closure#06.601`
- **共享前置（shared_prefix）**：`assembly -> api_plugin`: 启动期按配置 plugins 清单调用 Module.Build 静态拼装标准 PreHook/PostHook/Consumer/Tool
- **分叉点（divergence_point）**：主/子 Agent 工具调用（含常规、MCP、skill_load）与出站交付的治理拦截及落盘路径

| 维度 | 变更前（Before） | 变更后（After） |
|---|---|---|
| 守卫条件 | api/plugin 分裂为 8 种接口与 3 套裁决词；治理靠 assembly 外围 task.Wrap 包装，子 Agent bindFaces 的 MCP/skill_load 未包装直通逃逸且输入事实触发双重 After pass | PreHook[T] 统一返回 (T, Verdict, error) 短路组合；Loop.dispatch 内核直接强制执行 PreHook[Call] 裁决与结果落盘，主子共用单一输入观察与尾部动态 RoleSystem |
| 控制流分支 | `tool_subagent -> runtime_agent`: bindFaces 注册裸 MCP/skillLoadTool 绕过 task.Wrap，Loop.dispatch 直接调 native.Call 逃逸 Governor；`assembly -> runtime_delivery`: hostDeliveryJudger 在 factPipeline 报错时吞错返回 DispositionAllow（Fail-Open）并执行全量双写镜像 | `tool_subagent -> runtime_agent`: 薄委派绑定将全部工具资源交由同一 runtime/agent.Loop 回合内核托管（零 features/rl 反向导入）；`runtime_agent -> api_plugin`: Loop.dispatch 对一切工具调用统一执行 PreHook[Call] 链，遇 VerdictDeny/VerdictHold/error 立即阻断；`api_plugin -> features_governance`: 治理与审批模块作为标准 PreHook[Call] 按声明顺序代数串联求值 |

- **共享收尾（shared_suffix）**：`runtime_agent -> api_plugin`: 结果事实落盘后唯一触发一次 PostHook 观测链（含遥测、压缩判定与 RL 同构轨迹采集）

#### 时序分叉 SEQ-02：6 角色无损单层 FactStore 点读/追加/扫描与单次解码抗抖动检索

- **参与者**：runtime_agent、memory_search、memory_ledger、api_durable | **等价性**：`排他写锁、幂等/异文冲突拒绝、SHA-256 完整性重验、大原文分段续读、切卷归档具名报损及任务/治理/审批同屏障批写 6 项能力 100% 等价保全` | **承载叶**：`03-single-layer-factstore-and-search#03.301`, `03-single-layer-factstore-and-search#03.302`
- **共享前置（shared_prefix）**：`runtime_agent -> api_durable`: 携带明确 Scope（Framework 或 Session）发起新事实追加、分段续读或按条件扫描检索
- **分叉点（divergence_point）**：底层事实编码结构、新键判重路径、前缀扫描过滤时机与向量检索候选解码缓存策略

| 维度 | 变更前（Before） | 变更后（After） |
|---|---|---|
| 守卫条件 | 1 条事件拆为 5 类 KV 键套娃；已有 history.log 会话每次提交新键均跌入 repairedPosition 全扫历史；冷摘要查询零 Scope 唤醒全休眠会话并白读两遍历史大正文；StoreSearcher 3 倍解码且 N>1024 顺序扫描 0% 命中 | 单层紧凑帧内联帧头与正文偏移；O(1) 帧头偏移索引判重；Scan 仅在目标 Scope 过滤帧头命中后才 ReadAt 正文；ReadSlice 直接按字节偏移 ReadAt；StoreSearcher 单次解码且抗顺序扫描冲刷 |
| 控制流分支 | `memory_ledger -> memory_ledger`: 新键未命中热表即全盘流式重扫 history.log，且 kvOriginalStore.byKey 无界驻留全部已提交正文；`memory_search -> memory_ledger`: QueryEvents + Reference + Text 对同一候选重复 3 次读取解码，N>1024 全扫冲空 LRU | `memory_ledger -> memory_ledger`: 单层 Scope 帧头偏移索引 O(1) 回答新键不存在，Scan 跳过未命中帧 Body，ReadSlice 定点 ReadAt 指定字节窗；`memory_search -> memory_ledger`: 单趟扫描单次读取候选文本并在抗扫描冲刷有界缓存中稳定命中已缓存向量 |

- **共享收尾（shared_suffix）**：`memory_ledger -> runtime_agent`: 返回经 SHA-256 完整性校验的精确事实记录或分段字节

#### 时序分叉 SEQ-03：统一 (consumer, scope) 显式空态恢复协议（消除跨会话漏回放与已结义务复活）

- **参与者**：assembly、runtime_checkpoint、runtime_delivery、runtime_compress、features_meditation | **等价性**：`有检查点切面的已覆盖状态零重复执行外部副作用，切点后增量与无切点新消费者在任意会话上 100% 精确闭合` | **承载叶**：`02-uniform-core-contracts#02.202`, `05-core-and-feature-modules-reassembly#05.501`, `05-core-and-feature-modules-reassembly#05.502`
- **共享前置（shared_prefix）**：`assembly -> runtime_checkpoint`: 进程重启或休眠会话唤醒时对已注册的全部 StatefulConsumer 执行状态恢复与增量回放
- **分叉点（divergence_point）**：恢复覆盖判定维度与消费者零待办项空状态的快照/加载语义

| 维度 | 变更前（Before） | 变更后（After） |
|---|---|---|
| 守卫条件 | 全局一维 restoredSlices[name] 混装所有会话切片且硬编码 7 个 fallbackSlices；会话无欠账时省略切片且先装旧 framework 切点再做无清理叠加，复活已发送 sent 义务与已答压缩请求 | 零 fallbackSlices 特权；严格按 (consumer, scope) 二维定位最新单一水位，零待办项写入显式空状态字节并在 Restore 时整块替换该 Scope 状态，缺该二维切点则仅对该 Scope 全回放 |
| 控制流分支 | `runtime_checkpoint -> runtime_delivery`: 装入旧 framework 未结欠账后遇省略切片的新会话检查点跳过中间 sent 事实，绕过链核验触发重发 | `runtime_checkpoint -> runtime_delivery`: 读取 (delivery, session) 最新显式空切片整块清空该会话内存欠账，并仅重放该切点后的新增事实；`runtime_checkpoint -> features_meditation`: 连同 compress 与 meditation 水位统一经同一 StatefulConsumer 协议恢复，零 anchors.json 旁路文件 |

- **共享收尾（shared_suffix）**：`runtime_checkpoint -> assembly`: 所有内置与扩展消费者在一致水位上就绪并开放新输入受理

#### 状态机 SM-01：单层 FactStore 原子批写、会话切卷归档与中部损坏零截断状态机

- **状态集**：`ScopeClosedOrDormant`, `ScopeActiveReady`, `HistoryRotatedAndSynced`, `CorruptRefused`
- **不变量**：
  - 每个 Scope 物理隔离于独立目录（framework/ 或 sessions/<agent>/<session>/），新建多级祖先目录、新建日志文件、尾残截断与切卷 os.Rename 均执行完整文件与目录 fsync 屏障
  - 中部出现 8 字节全零（后方仍有非零字节）、损坏超界帧长、CRC32C 失配或 JSON 头损坏时一律具名返回 ErrArchiveCorrupt，严禁静默 os.Truncate 抹除后续合法历史

| 转移 | 状态迁移 | 事件 / 守卫 / 动作 | 异常后置 disk | 异常后置 memory | 异常后置 retry | 承载叶 |
|---|---|---|---|---|---|---|
| `T1_OpenAndAppend` (`~ modify`) | `ScopeClosedOrDormant -> ScopeActiveReady` | `按需打开目标 Scope 并执行 FactStore.Append 原子批写` / 持有存储根写锁（写模式）、目录非旧多键/分片遗留布局且现有日志无中部损坏帧 / 逐级创建并 fsync 新目录，校验/截断纯掉电半写尾残并 fsync，经内存帧头索引 O(1) 判重/冲突核验后追加单帧并执行文件 Sync() | 同键异文冲突或 I/O 失败不发布新帧；仅真实尾部未写完残帧在重开时截断并 Sync，已确认帧字节零改动 | 返回 ErrContentConflict 或持久屏障错误，帧头偏移索引不混入未落盘记录，无无界正文缓存累积 | 幂等同文重提返回 AlreadyPresent；I/O 恢复后重开 Scope 可从精确帧边界继续顺序追加 | `03-single-layer-factstore-and-search#03.301` |
| `T2_RotateToHistory` (`~ modify`) | `ScopeActiveReady -> HistoryRotatedAndSynced` | `会话检查点落盘后触发 RotateToHistory 收缩活动日志` / 切点前脱离活动保留集的老帧已无消费者 RequiredFacts 引用 / 将迁出帧追加写入同目录 history.log 并 Sync（含首次创建父目录 Sync），写出新 active.log.tmp 并 Sync，os.Rename 原子替换后立即 Sync 父目录并更新帧头偏移索引 | 任一步骤 Sync 或 Rename 失败均保留完整可读的原事实集合（最坏在 active 与 history 重叠并由 ID 幂等去重），零事实丢失 | 具名上浮屏障错误，不切换到未完成替换的偏移视图 | 下次检查点周期重新执行 RotateToHistory 可幂等完成收缩 | `03-single-layer-factstore-and-search#03.301` |
| `T3_DetectMidFileCorruption` (`~ modify`) | `ScopeClosedOrDormant -> CorruptRefused` | `打开或扫描遇到中部零帧头（后随非零数据）、中部越界长度或 CRC32C 失配` / 损坏位置后方存在非零字节或帧校验和不匹配 / 立即中止并具名返回 ErrArchiveCorrupt（文件缺失则返回 ErrArchiveMissing），严禁调用 os.Truncate | 损坏文件保持原始字节 100% 零修改，保护后方合法历史供取证修复；健康兄弟会话不受牵连 | 该损坏 Scope 不发布半截索引，recall/读取接口原样上浮具名损坏错误而非伪装成不存在 | 外部修复文件或隔离损坏会话目录前，重复读取确定性返回同一具名损坏错误 | `03-single-layer-factstore-and-search#03.301` |

#### 状态机 SM-02：极薄静态组合根启动、(consumer, scope) 统一恢复与优雅排空状态机

- **状态集**：`StaticBooting`, `UniformRestoring`, `ServingImmutable`, `DrainingAndClosed`
- **不变量**：
  - 运行期无 Reload/GenRegistry 多代切换，Bindings 与 Module 管线自 ServingImmutable 起不可变
  - 所有有状态消费者（内置与扩展）统一按 (consumer, scope) 显式状态替换加切点后增量回放恢复，零 fallbackSlices 特权

| 转移 | 状态迁移 | 事件 / 守卫 / 动作 | 异常后置 disk | 异常后置 memory | 异常后置 retry | 承载叶 |
|---|---|---|---|---|---|---|
| `T1_StaticAssembleAndRestore` (`~ modify`) | `StaticBooting -> UniformRestoring` | `assembly.Boot / Assemble 解析严格配置并实例化注册表中的选装 Module` / 配置无未知/已废弃字段，全部声明 Module.Build 参数自校验通过且 FactStore 成功打开 / 一次性构建不可变 Bindings 与同构 Loop，按活跃 Scope 装载各 StatefulConsumer 的最新显式切片（含显式空态）并回放切点后事实 | 非法配置、未知插件或损坏检查点在启动期具名拒绝，不写入任何新事实 | 已打开的 FactStore 与模块资源按逆序干净关闭，不留后台泄漏协程或进程全局残留表 | 修正配置或清理错误输入后重新调用 Boot 即可干净启动 | `01-debt-purge-and-hotreload-removal#01.102`, `02-uniform-core-contracts#02.202`, `06-thin-assembly-and-hosts-closure#06.601` |
| `T2_ServeAndDrainClose` (`~ modify`) | `UniformRestoring -> DrainingAndClosed` | `进入 ServingImmutable 处理主/子同构回合与出站交付后收到 Close 信号` / 关闭闸门原子置位拒绝新输入，等待在途回合、异步工具与检查点刷盘排空 / 排空在途消费段与交付重试定时器，刷写最终持久屏障并关闭 FactStore 释放目录写锁 | 已提交回合与结算事实均经 fsync 落盘，未完成外部动作保留未结义务供新进程重启接管 | 关闭闸门后新请求具名拒绝，所有消费者协程与文件句柄确定性回收 | 新进程（含更新配置后的重启进程）在同一数据根调用 Boot 按统一 Consumer 协议无缝续接 | `04-isomorphic-agent-and-tools#04.401`, `05-core-and-feature-modules-reassembly#05.501`, `06-thin-assembly-and-hosts-closure#06.601`, `06-thin-assembly-and-hosts-closure#06.603` |

## D2 域表

| 域 | 职责 | 依赖 | 被依赖方 | 接口面 | 禁止 |
|---|---|---|---|---|---|
| 01-debt-purge-and-hotreload-removal | 物理清除全部非 ADR 负债文档、5 条文档与形状棘轮门禁、1712 行伪契约索引注释、27 份生产内嵌 skeleton_assert 断言文件以及纵贯 5 域的 ADR-0007 运行期多代热更垂直柱（立 ADR-0008 与极简 README.md），将 runtime/state.Bindings 收敛为启动期静态不可变绑定 | 无 | 02-uniform-core-contracts | cli.NewCLI / cli.Main / runtime/state.Bindings / runtime/state.NewBindings | 禁止删改 docs/adr/0001..0007.md 既有历史记录（以新增 0008 显式取代 0007）、禁止误删运行期 resources/prompts/*.md 资产或保留的 tool/spec 包、禁止残留任何生产包 skeleton_assert.go 或 /reload 热更入口 |
| 02-uniform-core-contracts | 在 api/{durable,plugin,config,event} 与 runtime/checkpoint 确立四大统一度量衡正交契约：6 角色单层 FactStore、同构 PreHook/PostHook + 单一 Verdict 串联管线、ADR-0004 参数化 PluginMount/Module 注册表，以及零 fallbackSlices 豁免的 (consumer, scope) 显式空态有状态恢复协议 | 01-debt-purge-and-hotreload-removal | 03-single-layer-factstore-and-search、04-isomorphic-agent-and-tools、05-core-and-feature-modules-reassembly | api/durable.FactStore / api/plugin.Module / api/plugin.Pipeline / api/config.PluginMount / runtime/checkpoint.StatefulConsumer | 禁止在 api/plugin 保留多套冲突裁决枚举、禁止在 runtime/checkpoint 保留 fallbackSlices 内置特权豁免或全局一维 restoredSlices、禁止用省略切片代替零待办显式空态 |
| 03-single-layer-factstore-and-search | 物理删除 FileSegmentStore 与 kvOriginalStore 多键套娃及 3 个零调用死结构，落地每 Scope 单层帧日志 FactStore（完整承接 6 项生产角色、全目录树 fsync 与中部损坏零截断），并将 memory/replay 与 StoreSearcher 对齐至单次解码与扫描抗抖动有界向量缓存 | 02-uniform-core-contracts#02.201 | 04-isomorphic-agent-and-tools、05-core-and-feature-modules-reassembly | memory/ledger.OpenFactStore / memory/ledger.OpenTier / memory/search.NewStoreSearcher | 禁止把单条事实拆成多个 KV 键二次封装、禁止新键提交回退全扫 history.log、禁止跨休眠 Scope 零范围通扫白读正文、禁止中部零帧头/坏长帧静默 Truncate、禁止无界内存缓存全部已提交正文 |
| 04-isomorphic-agent-and-tools | 将工具 PreHook[Call] 治理裁决与结果事实落盘内聚进 runtime/agent.Loop.dispatch 内核，消除主/子 Agent 分叉、子输入双重 After pass 与 Backflow 内存回退旁路；擦净重装全部 7 个 tool/*（保留 tool/spec），薄化 tool/subagent 并物理切断其对 features/rl 的反向导入 | 02-uniform-core-contracts、03-single-layer-factstore-and-search | 05-core-and-feature-modules-reassembly、06-thin-assembly-and-hosts-closure | runtime/agent.NewLoop / tool/subagent.Builder / tool/spec.NewTool | 禁止任何工具（含子 Agent MCP 与 skill_load）绕过 Loop.dispatch 内核 PreHook[Call] 治理、禁止子 Agent 输入事实重复触发两次 PostHook、禁止落盘失败回退推进内存态、禁止 tool/* 导入 features/* 或 assembly |
| 05-core-and-feature-modules-reassembly | 将原特权核心消费者（delivery、compress、approval、query）与全部保留的 features/*（telemetry、governance、meditation、rl/sample 及 bench/*）改造为仅依赖公开四大标准契约（Module/PreHook/PostHook/StatefulConsumer/FactStore）的平权选装件，彻底消除空切片复活、宿主回调袋与 anchors.json 旁路文件 | 02-uniform-core-contracts、03-single-layer-factstore-and-search、04-isomorphic-agent-and-tools#04.401 | 06-thin-assembly-and-hosts-closure | runtime/delivery.NewHost / runtime/compress.NewConsumer / features/evolution/meditation.Module / features/evolution/governance.Module / features/telemetry.Module / features/rl.Module | 禁止保留 29 方法宿主回调袋或双写镜像、禁止零欠账省略切片导致旧 sent/compress 复活、禁止交付管线报错吞错 Fail-Open、禁止保留无 fsync 的 anchors.json 旁路文件、禁止 RL 采集静默吞错 |
| 06-thin-assembly-and-hosts-closure | 将 20,323 行的巨型 assembly 坍缩重装为仅执行静态配置解析、单层 FactStore 打开与统一 Module 注册表拼装的极薄组合根（物理移除 41 方法匿名接口、双写镜像、进程全局 skillLoads、fileFixer 内存回退与匿名嵌套塞装），对齐 cli、examples/{cli-host,wechat-bot}、集成测试与精简架构守卫，并在公共 Boot 入口完成涅槃重生全域闭环 | 04-isomorphic-agent-and-tools、05-core-and-feature-modules-reassembly | 无 | assembly.Boot / assembly.Assemble / cli.NewCLI / cli.Main | 禁止在 assembly 保留 syncDeliveryMirror 双写镜像、禁止保留 41 方法未导出匿名接口别名或匿名嵌入结构体字段伪装、禁止保留进程全局 var skillLoads 或文件事实落盘失败内存回退、禁止保留任何未接线的死特判符号 |

## D3 波次表

| 波次 | 工作项 | 并发与合单依据 | 解锁前置 |
|---|---|---|---|
| W1 | 01-debt-purge-and-hotreload-removal#01.101 | 拓扑波次自动推导与触碰集合单 | S5 主动审阅 --ack 签字与首日红在档 |
| W2 | 01-debt-purge-and-hotreload-removal#01.102 | 拓扑波次自动推导与触碰集合单 | W1 前置叶完成落账 |
| W3 | 02-uniform-core-contracts#02.201 | 拓扑波次自动推导与触碰集合单 | W2 前置叶完成落账 |
| W4 | 03-single-layer-factstore-and-search#03.301 | 拓扑波次自动推导与触碰集合单 | W3 前置叶完成落账 |
| W5 | 03-single-layer-factstore-and-search#03.302 | 拓扑波次自动推导与触碰集合单 | W4 前置叶完成落账 |
| W6 | 02-uniform-core-contracts#02.202 | 拓扑波次自动推导与触碰集合单 | W5 前置叶完成落账 |
| W7 | 04-isomorphic-agent-and-tools#04.401 | 拓扑波次自动推导与触碰集合单 | W6 前置叶完成落账 |
| W8 | 04-isomorphic-agent-and-tools#04.402 ∥ 05-core-and-feature-modules-reassembly#05.501 ∥ 05-core-and-feature-modules-reassembly#05.502 ∥ 05-core-and-feature-modules-reassembly#05.503 | 拓扑波次自动推导与触碰集合单 | W7 前置叶完成落账 |
| W9 | 06-thin-assembly-and-hosts-closure#06.601 | 拓扑波次自动推导与触碰集合单 | W8 前置叶完成落账 |
| W10 | 06-thin-assembly-and-hosts-closure#06.602 | 拓扑波次自动推导与触碰集合单 | W9 前置叶完成落账 |
| W11 | 06-thin-assembly-and-hosts-closure#06.603 | 拓扑波次自动推导与触碰集合单 | W10 前置叶完成落账 |

## D4 合并规则

### 叶级精确写面

- `01-debt-purge-and-hotreload-removal#01.101`：`.github/workflows`, `CHANGELOG.md`, `CONTRIBUTING.md`, `GLOSSARY.md`, `README.en.md`, `README.md`, `api`, `assembly`, `bench`, `cli`, `cli/cli.go`, `cli/debt_purge_anchor_test.go`, `docs`, `examples`, `features`, `golden/runtime`, `internal`, `memory`, `openspec/agents.md`, `openspec/changes/LEDGER.md`, `openspec/changes/archive`, `openspec/changes/checkpoint-driven-retention`, `openspec/changes/config-surface-normalization`, `openspec/changes/event-driven-consumption`, `openspec/changes/online-rl-training`, `openspec/changes/post-training-data-loop`, `openspec/changes/runtime-simplicity-features`, `openspec/changes/runtime-streaming-increments`, `openspec/specs`, `runtime`, `scripts`, `tests`, `tool`
- `01-debt-purge-and-hotreload-removal#01.102`：`api/config`, `api/event`, `assembly`, `cli`, `examples`, `features/evolution`, `features/rl`, `golden/runtime`, `runtime/query`, `runtime/state`, `runtime/state/binding.go`, `runtime/state/static_bindings_anchor_test.go`, `tests`, `tool/exec`
- `02-uniform-core-contracts#02.201`：`api/config`, `api/document`, `api/durable`, `api/event`, `api/plugin`, `api/plugin/material.go`, `api/plugin/uniform_contracts_anchor_test.go`, `api/view`
- `02-uniform-core-contracts#02.202`：`runtime/checkpoint`, `runtime/checkpoint/quiet.go`, `runtime/checkpoint/uniform_consumer_anchor_test.go`
- `03-single-layer-factstore-and-search#03.301`：`memory/doc.go`, `memory/event_body.go`, `memory/event_body_test.go`, `memory/ledger`, `memory/ledger/config.go`, `memory/ledger/single_layer_factstore_anchor_test.go`, `memory/partition.go`, `memory/partition_test.go`, `memory/query_events.go`, `memory/recall.go`, `memory/replay.go`
- `03-single-layer-factstore-and-search#03.302`：`memory`, `memory/embedder`, `memory/replay`, `memory/search`, `memory/search/scan_resistant_search_anchor_test.go`, `memory/search/store_searcher.go`
- `04-isomorphic-agent-and-tools#04.401`：`runtime/agent`, `runtime/agent/isomorphic_dispatch_anchor_test.go`, `runtime/agent/loop.go`, `runtime/state`, `runtime/task`, `runtime/task/approval`
- `04-isomorphic-agent-and-tools#04.402`：`tool/exec`, `tool/file`, `tool/knowledge`, `tool/mcp`, `tool/recall`, `tool/spec`, `tool/subagent`, `tool/subagent/builder.go`, `tool/subagent/subagent_clean_anchor_test.go`
- `05-core-and-feature-modules-reassembly#05.501`：`runtime/compress`, `runtime/delivery`, `runtime/delivery/dispatch.go`, `runtime/delivery/uniform_delivery_anchor_test.go`, `runtime/query`
- `05-core-and-feature-modules-reassembly#05.502`：`features/evolution/governance`, `features/evolution/meditation`, `features/evolution/meditation/meditation_module_anchor_test.go`, `features/evolution/meditation/reflection.go`, `features/telemetry`
- `05-core-and-feature-modules-reassembly#05.503`：`bench`, `features/rl`, `features/rl/capture.go`, `features/rl/rl_module_anchor_test.go`, `features/rl/sample`
- `06-thin-assembly-and-hosts-closure#06.601`：`assembly`, `assembly/host.go`, `assembly/thin_static_assembly_anchor_test.go`
- `06-thin-assembly-and-hosts-closure#06.602`：`assembly`, `assembly/hosts_alignment_anchor_test.go`, `assembly/run.go`, `cli`, `examples/cli-host`, `examples/contract`, `examples/wechat-bot`, `golden/runtime`, `scripts`, `tests/integration`
- `06-thin-assembly-and-hosts-closure#06.603`：`assembly/host.go`, `assembly/nirvana_coherence_anchor_test.go`

### 架构禁止依赖边

- 禁止依赖边 `api_durable -> assembly`：契约叶子严禁反向依赖组合根
- 禁止依赖边 `api_plugin -> assembly`：契约叶子严禁反向依赖组合根
- 禁止依赖边 `api_config -> assembly`：契约叶子严禁反向依赖组合根
- 禁止依赖边 `memory_ledger -> runtime_state`：持久底座严禁反向依赖 runtime 层
- 禁止依赖边 `memory_ledger -> runtime_agent`：持久底座严禁反向依赖 runtime 层
- 禁止依赖边 `memory_ledger -> features_rl`：持久底座严禁反向依赖 features 层
- 禁止依赖边 `memory_ledger -> assembly`：持久底座严禁反向依赖组合根
- 禁止依赖边 `memory_search -> runtime_state`：检索层严禁反向依赖 runtime 层
- 禁止依赖边 `memory_search -> assembly`：检索层严禁反向依赖组合根
- 禁止依赖边 `runtime_agent -> features_rl`：执行内核严禁反向依赖 features 特性包
- 禁止依赖边 `runtime_agent -> features_governance`：执行内核严禁反向依赖 features 特性包
- 禁止依赖边 `runtime_agent -> assembly`：执行内核严禁反向依赖组合根
- 禁止依赖边 `runtime_checkpoint -> features_governance`：恢复协调器严禁反向依赖 features 特性包
- 禁止依赖边 `runtime_checkpoint -> assembly`：恢复协调器严禁反向依赖组合根
- 禁止依赖边 `runtime_delivery -> assembly`：交付模块严禁反向依赖组合根
- 禁止依赖边 `runtime_compress -> assembly`：压缩模块严禁反向依赖组合根
- 禁止依赖边 `tool_subagent -> assembly`：工具适配层严禁反向依赖组合根
- 禁止依赖边 `tool_spec -> assembly`：保留的 spec 工具叶子严禁反向依赖组合根

## D5 三级验收

- 一级直译症状锚：`go test ./assembly -run '^(TestNirvanaMinimalKernelUniformContractsAndIsomorphism|TestNirvanaModularReassemblyZeroBypassesAndZeroDocDebt)$' -count=1 -v`（首日红日志 `acceptance/red/C14.txt`）
- 域级规格验收：各域 `specs/*/spec.md` 场景与 `acceptance/claims.tsv` 双向闭合
- 叶级三锚验收：每叶绑定正锚、负锚与非测试消费者锚并经 `leaf done` 落账

## 约束

- [C1] (MUST, witness=test) 非 ADR 负债文档、5 条文档/形状棘轮锁链、伪契约注释与生产 skeleton_assert.go 彻底清零并立 ADR-0008：当 扫描仓库文档树、生产 Go 包文件、源码注释与 scripts/gates 门禁套件，则 除 docs/adr/0001..0008.md、极简根 README.md、LICENSE、运行期 resources/prompts/*.md 与当前活跃变更目录外无任何非 ADR 负债文档，全仓零生产 skeleton_assert.go、零 `// 契约: docs/` 锁链注释，且精简后的 lint 门禁剔除全部文档体量/死链/概念形状计数棘轮
- [C2] (MUST, witness=test) 物理拔除 ADR-0007 多代热更垂直柱与在线进化发布审批门，Bindings 收敛为静态不可变绑定：当 检查 runtime/state、features/evolution、features/rl、tool/exec、api/event、assembly 与 cli 的符号及导入结构并构建静态 Bindings，则 GenRegistry/Publisher/Reload/ModelLease/LeaseRuntime 及 features/evolution 根包物理移除，cli 不再暴露 /reload 端点，Bindings 启动期一次性构建只读生效并对未知 Agent 具名拒绝
- [C3] (MUST, witness=test) 统一度量衡一、二、四：FactStore、同构 PreHook/PostHook + 单一 Verdict 与参数化 Module 契约闭合：当 通过 api/durable、api/plugin 与 api/config 装配串联多个 PreHook/PostHook 及带 with 参数的 PluginMount Module，则 FactStore 统一定义 6 角色存储接口；RequestHook/CallHook/DeliveryHook 共享同构 PreHook 签名与唯一 Verdict{Allow,Hold,Deny} 枚举且按序串联短路 FailClosed；PluginMount 同时支持裸名与参数化声明并在非法参数或非法模块时具名拒绝
- [C4] (MUST, witness=test) 统一度量衡三：零 fallbackSlices 豁免的 (consumer, scope) 显式空态有状态消费者恢复协议：当 在多会话环境下部分会话含新消费者切片、部分会话为旧切点、部分会话拍下零待办显式空态切点后重启恢复，则 runtime/checkpoint 零 fallbackSlices 特权名单；每个 (consumer, scope) 独立定位单一水位并整块替换状态（显式空态彻底清空该会话旧内存项），缺自身二维切点的会话对该消费者完整回放而绝不被其他会话切片全局误判覆盖
- [C5] (MUST, witness=test) 剥除双层套娃落地 6 角色零有损单层 FactStore：O(1) 判重零历史重扫、ReadSlice 字节直读、全目录 fsync 与中部损坏零截断：当 在含多休眠会话与大体积 history.log 的存储根上执行新事实提交、同键幂等/异文冲突、大原文字节分段读、按 Scope 类型/时间窗扫描、切卷收缩及注入中部零帧头/坏长帧损坏，则 SegmentStore/kvOriginalStore 多键套娃与 RetentionWindows/BlobCount/按行 ReadSegment 物理清零；6 项生产角色 100% 兑现，新键提交与 Scope 扫描零读取兄弟会话或无关历史正文，新建祖先目录/切卷/截断均完成 fsync，且中部零帧头与坏长帧具名返回 ErrArchiveCorrupt 绝不截断后方合法历史
- [C6] (MUST, witness=test) memory/replay 与 StoreSearcher 对接单层 FactStore，消除 3 倍解码与 N>cap 顺序扫描 0% 命中抖动：当 在授权分区候选事件数 N 大于向量缓存容量上限（如 N=2048 > cap=512）的真实单层 FactStore 上连续发起混合检索与三龄段折叠重放，则 单次检索对每条候选事件最多解码 1 次正文，且第 2 次相同检索对已缓存的 cap 条事件保持 100% 向量缓存命中（消除固定顺序全扫 0% 命中率 LRU 抖动），越权会话与撤回项零可见
- [C7] (MUST, witness=test) runtime/agent.Loop.dispatch 内核统一执行全工具面 PreHook[Call] 治理与单次 PostHook，拔除内存回退旁路：当 主 Agent 与委派子 Agent 回合分别触发常规工具、MCP 工具与 skill_load 工具，并注入 PreHook 拒绝/报错、观察计数及 Backflow 落盘失败，则 所有来源工具在 Loop.dispatch 内核统一受 PreHook[Call] FailClosed 拦截与结果落盘，子 Agent 输入事实严格只执行 1 次 PostHook，主子一致携带尾部动态 RoleSystem（含 PromptSource 与实例级已加载技能），且落盘失败立即阻断绝不推进内存态
- [C8] (MUST, witness=test) 7 个 tool/* 擦净重装（保留 tool/spec），薄化 tool/subagent 切断 features/rl 反向边并闭合 MCP/续轮/窗口同构：当 审计 tool/* 全包导入边并通过 tool/subagent（Tool 与 Target 两种入口）调用携带 MCP/skills 的动态子 Agent、执行多轮续调及运行 tool/spec 与 tool/recall，则 tool/* 零导入 features/* 或 assembly；tool/spec 完整保留可用；子 Agent 的 MCP 与 skill_load 工具受内核治理拦截、Target 与 Tool 一致支持续轮、动态子 Agent 继承默认窗口预算，且结算失败原样上浮不吞错
- [C9] (MUST, witness=test) delivery、compress、approval 与 query 按统一 Consumer/Hook 平权选装，显式空态根除已发送义务复活：当 会话存在旧检查点未结交付欠账与压缩请求，随后完成发送（落 sent 事实）并答复压缩使待办归零、拍下新会话检查点后崩溃重启，或交付裁决管线报错，则 delivery 与 compress 写入显式空状态切片并在重启时整块清空旧欠账，已发送消息绝不重发、已答压缩请求绝不复活且无需全库补扫；交付管线报错严格 FailClosed 阻断；approval 作为标准 PreHook[Call] 返回 VerdictHold 挂起
- [C10] (MUST, witness=test) telemetry、governance 与 meditation 按参数化 Module 自解码重装，物理移除 anchors.json 旁路文件：当 经参数化 Module.Build 装载 telemetry、governance 与 meditation 并驱动充电激活、消费推进水位与进程重启恢复，则 三模块均通过 Module 自校验参数产出标准 Hook/Consumer；meditation 能量与水位完全经统一 StatefulConsumer 与单层 FactStore 持久化恢复，磁盘零生成 anchors.json 旁路文件，非法模块参数在装配期具名拒绝
- [C11] (MUST, witness=test) features/rl（含 sample）与 bench/* 按统一观察 Module 重装，主子同构采集真实链上 DecisionID 且零吞错：当 挂载 RL 轨迹采集 Module 驱动主 Agent 与委派子 Agent 回合、执行 sample 门校验与 bench 台架编译测试，并注入采集落盘错误，则 主/子回合轨迹统一携带链上真实 DecisionID、PromptVersion 与 ToolOrder，落盘错误显式计入损失并上浮（零静默吞错），且 features/rl/sample 与 bench/* 全包通过
- [C12] (MUST, witness=test) assembly 坍缩为极薄静态组合根：拔除 41 方法匿名接口、双写镜像、全局 skillLoads、文件事实内存回退与嵌套塞装：当 审计 assembly 包生产源码行数、结构体递归展开字段数、全局可变变量与匿名接口，并并发启动两个同名 AgentID 的 Host 实例及注入文件事实落盘错误，则 assembly 零 41 方法匿名接口、零 syncDeliveryMirror 双写镜像、零匿名嵌入塞装结构体、零进程全局 skillLoads（双同名 AgentID Host 技能加载完全隔离），文件事实落盘失败立即 FailClosed 拒绝请求，且 assembly 非测试代码压降至 <=4500 LOC
- [C13] (MUST, witness=test) cli、examples/cli-host 与 examples/wechat-bot 双独立宿主模块、集成测试及精简架构守卫全量对齐：当 构建并运行 cli、examples/cli-host、examples/wechat-bot、tests/integration/... 以及精简后的 scripts/lint.sh 架构与三挂点守卫，则 三份 go.mod 构建与宿主装配测试全绿，golden/runtime 注册表与现树真实模块及持久真相面 100% 一致且零残留 rustviking/Observer/0007 过时条目
- [C14] (MUST, witness=test) 公共 Boot 入口涅槃重生端到端闭环：极简底盘四大度量衡同构、6 角色单层存储、全模块可插拔选装与零文档负债：当 经公共 assembly.Boot 分别以「零可选特性最小底盘」与「全量选装工作集（含 tool/spec、delivery、compress、approval、governance、telemetry、meditation、rl）」运行多会话回合、子 Agent MCP/skill_load 委派、分段召回、混合检索、检查点切卷与进程重启恢复，则 四大统一度量衡契约、6 角色零有损单层 FactStore、主子全工具面 FailClosed 治理、零复活 (consumer, scope) 恢复、全选装模块零私有后门可插拔及零非 ADR 文档负债端到端同时成立
