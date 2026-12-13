# Proposal: storage-purity-and-runtime-decomposition

## Why

消除基线 fd31b1fe 遗留的五组设计承诺与实际运行背离根因：按 durable.Scope 纯化存储读写并守护损坏历史日志零截断与冷启动惰性打开热 WAL、单轨收口 api/plugin.Material、将系统提示词与可用插件清单及未结任务执行情况和 EnvironmentInject 统一迁入请求尾部常驻动态上下文并下线 environment_block 开关、为混合检索 vectorLeg 补齐纯内存派生向量缓存、以及将压缩折叠与交付账本与检查点恢复三大子系统从 assembly/ 下沉且不抬升概念预算棘轮

### 用户原话症状

- **S1**：「会话物理目录已分家但读写与未答尾扫描仍跨全仓会话枚举，openSessionHistory 急切整文件读入且把中间帧损坏误当短尾截断，冷启动无条件打开全部休眠会话热 WAL」
- **S2**：「api/plugin.Instance 同时维持 Port() 与 Material() 两套契约读面，保留不必要的向后兼容双轨」
- **S3**：「上下文应在尾部注入动态上下文，动态上下文包括系统提示词、可用插件（tool、skill）、任务执行情况与环境注入块，前部仅保留历史会话前缀且下线 environment_block 开关」
- **S4**：「混合检索 vectorLeg 每次查询对全部不可变候选事件现算嵌入向量，缺少以事件存活身份为权威的纯派生内存缓存」
- **S5**：「组合根 assembly/ 堆叠压缩折叠、交付义务结算与检查点恢复三大领域引擎，需在零概念预算抬升下拆解下沉并完成全域契约同步」

### 必答一问

- 问：若全部 15 个叶任务与收尾门禁全绿归档，单会话读写或冷启动是否仍可能跨范围扫描休眠/损坏兄弟会话、提示词与技能热更是否仍会改动请求前部历史会话前缀、或兼容双轨与概念棘轮是否仍会回潮？
- 答：不会——单会话读写与热索引扫描均受 durable.Scope 硬约束且冷启动按框架切点二元字节水位跳过静态休眠会话，请求前部仅承载历史对话投影而系统提示词与插件及任务状态统一常驻尾部 RoleSystem，Port() 与 environment_block 已物理删除并由严格解码与反射契约测试及 C1-C10 变异击杀闭锁。

## What Changes

- **01-scoped-storage-and-lazy-boot**（M1: 存储范围纯化、历史流式定点读与冷启动惰性打开热 WAL）：按 durable.Scope 隔离存储读写与热索引尾扫描、流式定点读历史且中间损坏零截断、冷启动按框架切点水位跳过静态休眠会话 WAL
- **02-plugin-material-convergence**（M2: 插件 Material 单一契约收口与 Port() 双轨退役）：将 api/plugin.Instance 收口为 Name() + Material() 单一契约，删除全仓生产插件及范例中的冗余 Port() 兼容双轨
- **03-tail-dynamic-context**（M3: 请求尾部动态上下文统一常驻注入与 environment_block 下线）：零兼容移除 environment_block 开关，将系统提示词、可见技能正文、可用插件清单、未结任务执行情况与 Pipeline.InjectEnvironment 统一迁入请求尾部常驻 RoleSystem
- **04-derived-vector-recall**（M4: 混合检索 vectorLeg 纯内存派生向量缓存）：在 StoreSearcher 内建立以存活不可变事件引用和文本摘要为权威的纯内存派生向量缓存，消除重复查询全量重算并严守分区授权
- **05-assembly-subsystem-extraction**（M5: 组合根 assembly 三大子系统下沉与架构棘轮守恒）：将压缩折叠、交付义务账本与检查点恢复三大领域引擎从 assembly/ 下沉至 memory/replay、runtime/compress、runtime/delivery 与 runtime/checkpoint，保持概念预算棘轮零抬升
- **06-coherence-and-contract-sync**（M6: 全域契约快照、权威文档同步与公共宿主端到端联合验收）：刷新 Godoc API 快照与公开产品面基线、同步 EXTENSIONS/OPERATION/wiki 权威文档，并在公共宿主 Boot 入口完成五大问题域联合回归与全仓门禁验收
