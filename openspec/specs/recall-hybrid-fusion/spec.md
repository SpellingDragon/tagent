# recall-hybrid-fusion Specification

## Purpose
在 recall 统一入口的 query 模式融合向量与分词关键词两路检索(RRF 重排,k=60),提升同义改写等无共同关键词场景的召回;保持两段式票据召回哲学与 recall 工具声明恒定,向量不可用时逐字节退化为纯关键词路径。

## Requirements

### Requirement: query 模式 RRF 融合
recall 统一入口的 query 模式在向量可用时 SHALL 执行 hybrid 检索:向量 topK 与分词关键词 topK 并行取回,按 RRF(rank 倒数和,k=60)融合重排,截断至调用 limit。向量不可用(未配置/重建中/该分区无向量)时 SHALL 自动退化为纯关键词路径,行为与现状一致。

#### Scenario: 同义改写可召回
- **WHEN** 历史事件内容为"部署失败回滚",查询词为"上线出问题撤回了"(无共同关键词)且 embedding 已配置
- **THEN** 融合结果包含该事件的 EventReference

#### Scenario: 无向量时退化
- **WHEN** embedding 未配置,执行相同 query
- **THEN** 结果与现状纯关键词行为逐字节一致

### Requirement: 两段式召回哲学保持
融合结果 SHALL 保持 EventReference 票据形态;全文取回仍经既有 GetEvent/recall items 路径。语义检索 MUST NOT 直接返回事件全文。

#### Scenario: 融合结果为票据
- **WHEN** hybrid 检索命中
- **THEN** 返回含 EventKey/EventSummary 的引用列表,全文需经票据二次取回

### Requirement: recall 工具声明恒定
hybrid 升级 MUST NOT 改变 recall 工具的 Declaration(名称/描述/InputSchema);融合逻辑全部位于工具实现内部。

#### Scenario: 声明区零变化
- **WHEN** 对比 embedding 配置开启前后 recall 工具的 Declaration JSON
- **THEN** 完全一致(prefix-cache 不变量)

### Requirement: 融合在授权面上生效且保持票据形态

query 模式的 hybrid 融合（RRF, k=60）SHALL 仅在调用方**已授权**的分区/时间/类型/关系面上执行；授权过滤 MUST 先于/并列于融合；融合结果 SHALL 保持 `EventReference` 票据形态，全文经既有取回路径。

#### Scenario: 授权内融合命中

- **WHEN** 查询在授权分区内且 embedding 已配置
- **THEN** 融合结果包含匹配事件的 `EventReference`
- **AND** 不含未授权分区的任何事件

#### Scenario: 未授权不因融合越权（失败）

- **WHEN** 向量路命中的事件落在未授权分区
- **THEN** 该事件 MUST NOT 出现在结果中

#### Scenario: 声明恒定（并发）

- **WHEN** 对比 embedding 配置开启前后 recall 工具的 `Declaration` JSON
- **THEN** 完全一致（前缀缓存不变量）

### Requirement: 向量检索支路对存活不可变事件复用纯派生内存缓存 [C9]

混合检索的向量支路 SHALL 以存储源当前持有的事件引用与候选文本摘要作为唯一权威，在内存中缓存已计算事件的嵌入向量；在连续检索中对文本未变且仍存活的候选事件 MUST 直接复用缓存向量而不重复调用嵌入模型，当事件引用失效或文本摘要改变时 MUST 自动失效并按需重建，且 MUST NOT 建立独立持久化向量文件或泄露未授权分区事件。

#### Scenario: 重复查询复用已缓存候选向量且新事件增量计算

- **WHEN** 对持有若干不可变历史事件的存储源连续发起多次不同查询词的混合检索，并在两次检索之间追加新事件
- **THEN** 已缓存的历史候选事件在后续检索中的嵌入调用次数为零，仅查询词与新追加事件触发嵌入调用，且召回排序结果与全量现算完全一致（`TestVectorLegCachesImmutableCandidateEmbeddingsAcrossQueries`）

#### Scenario: 引用撤回与文本变更自动失效且严守分区授权

- **WHEN** 某已缓存事件从存储引用集撤回或候选文本更新，或以受限授权分区集合发起检索
- **THEN** 撤回事件从缓存剔除、文本变更事件重新计算向量，且未授权分区的已缓存事件绝不出现在检索结果中（`TestVectorLegEvictsWithdrawnReferencesAndRebuildsOnDigestChange`、`TestVectorLegRespectsPartitionAuthorizationOnCachedVectors`）

### Requirement: StoreSearcher 单遍候选扫描、锁外嵌入与有界 LRU [C6]

`StoreSearcher.Search` 在同一次混合检索中对授权分区事件源 SHALL 仅执行单遍候选读取以同时服务词法腿与向量腿，对未命中缓存的文本调用 `Embedder.Embed` MUST 在存储锁与缓存互斥锁之外执行，且内存派生向量缓存 SHALL 受容量上限约束并按 LRU 淘汰最久未访问条目及已撤回事件。

#### Scenario: 单遍读取锁外嵌入且超预算按 LRU 稳定淘汰

- **WHEN** 向 `MaxCachedVectors` 受限的 `StoreSearcher` 写入超过上限的不可变事件并连续执行混合检索与事件撤回
- **THEN** 每次 `Search` 仅触发一次底层候选扫描，`Embed` 调用期间不持锁，缓存条目数恒不超上限且最久未用条目与已撤回条目确定性淘汰（`TestStoreSearcherSinglePassLockFreeEmbedAndBoundedLRU`、`TestStoreSearcherLRUEvictsOldestAndWithdrawnWithoutCrossPartitionLeak`）

### Requirement: 分区事件内存派生摘要索引与亚线性定点解码 [C7]

段存储层 SHALL 在内存中维护以持久原文为唯一权威的分区事件派生摘要索引（记录分区、毫秒时间戳、事件类型、会话标识与事件键，随加载、提交与撤回同步更新）；无关键字的 `QueryEvents` 查询 SHALL 先经内存索引完成分区、类型、会话、时间窗过滤与分页裁剪，再仅对命中的结果页定点读取并解码 JSON 载荷。

#### Scenario: 大分区窄窗口与类型查询仅解码命中页且撤回即时不可见

- **WHEN** 单分区存在数百条混合类型历史事件，调用方按指定 `EventTypes`、时间窗与 `Limit` 执行 `QueryEvents`，随后撤回其中一条命中事件再查
- **THEN** 底层载荷解码次数严格等于命中页条目数而非全分区事件总数，且被撤回事件立即从后续查询结果消失、越权分区请求被拒绝（`TestSublinearQueryEventsDecodesOnlyMatchedWindowAndType`、`TestQueryEventsIndexDropsWithdrawnAndRejectsUnauthorizedPartition`）
