## ADDED Requirements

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
