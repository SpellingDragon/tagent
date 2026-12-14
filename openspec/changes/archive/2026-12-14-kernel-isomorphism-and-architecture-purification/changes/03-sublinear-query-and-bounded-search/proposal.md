# Proposal: 03-sublinear-query-and-bounded-search

## Why

M3: 分区事件亚线性查询与 StoreSearcher 单遍有界 LRU：将 StoreSearcher 改为单遍扫描、锁外嵌入与有界 LRU 淘汰，并在 FileSegmentStore 建立纯内存派生摘要索引使 QueryEvents 下推过滤仅定点解码命中载荷

## What Changes

- `03.301`：重构 memory/search/store_searcher.go 将 keywordLeg 与 vectorLeg 合并为单遍分区扫描、保持锁外调用 embedder.Embed，并将 vectors 升级为带默认与可配容量上限的 list.List+map 有界 LRU
- `03.302`：在 FileSegmentStore 内构建随加载/提交/撤回同步更新的内存派生事件摘要索引并扩展下推查询接口，改造 assembly/read.go 的 tierQuerySource.QueryEvents 实现无关键字查询仅定点解码 Limit 命中项

## 边界与依赖

- 依赖：01-unidirectional-layers-and-state-ownership#01.101、05-honest-durable-storage#05.501
- 被依赖方：06-coherence-and-ratchet-closure
- 接口面：memory/search.NewStoreSearcher / StoreSearcher.Search / assembly.QueryEvents
- 禁止：禁止持久化第二真相索引文件、禁止在存储锁或 s.mu 内同步调用 embedder.Embed、禁止跨授权分区泄漏缓存向量或索引记录
