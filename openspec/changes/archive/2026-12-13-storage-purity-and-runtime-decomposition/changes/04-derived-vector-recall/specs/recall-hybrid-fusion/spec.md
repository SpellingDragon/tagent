## ADDED Requirements

### Requirement: 向量检索支路对存活不可变事件复用纯派生内存缓存 [C9]

混合检索的向量支路 SHALL 以存储源当前持有的事件引用与候选文本摘要作为唯一权威，在内存中缓存已计算事件的嵌入向量；在连续检索中对文本未变且仍存活的候选事件 MUST 直接复用缓存向量而不重复调用嵌入模型，当事件引用失效或文本摘要改变时 MUST 自动失效并按需重建，且 MUST NOT 建立独立持久化向量文件或泄露未授权分区事件。

#### Scenario: 重复查询复用已缓存候选向量且新事件增量计算

- **WHEN** 对持有若干不可变历史事件的存储源连续发起多次不同查询词的混合检索，并在两次检索之间追加新事件
- **THEN** 已缓存的历史候选事件在后续检索中的嵌入调用次数为零，仅查询词与新追加事件触发嵌入调用，且召回排序结果与全量现算完全一致（`TestVectorLegCachesImmutableCandidateEmbeddingsAcrossQueries`）

#### Scenario: 引用撤回与文本变更自动失效且严守分区授权

- **WHEN** 某已缓存事件从存储引用集撤回或候选文本更新，或以受限授权分区集合发起检索
- **THEN** 撤回事件从缓存剔除、文本变更事件重新计算向量，且未授权分区的已缓存事件绝不出现在检索结果中（`TestVectorLegEvictsWithdrawnReferencesAndRebuildsOnDigestChange`、`TestVectorLegRespectsPartitionAuthorizationOnCachedVectors`）
