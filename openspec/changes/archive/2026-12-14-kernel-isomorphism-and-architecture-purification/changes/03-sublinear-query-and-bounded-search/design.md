# Design: 03-sublinear-query-and-bounded-search

03.301 先在 memory/search 完成单遍候选读取、锁外 Embed 与 list.List+map 有界 LRU；03.302 在 05.501 存储底座稳定后于 FileSegmentStore 构建随加载/提交/撤回同步维护的内存派生摘要索引并接通 assembly/read.go 下推查询。

- `03.301` 触碰集：`memory/search/store_searcher.go`, `memory/search/store_searcher_test.go`, `memory/search/fusion_test.go`, `memory/search/bounded_lru_anchor_test.go`
- `03.302` 触碰集：`memory/query_events.go`, `memory/ledger/segment_store.go`, `memory/ledger/segment_query_index.go`, `memory/ledger/segment_store_test.go`, `assembly/read.go`, `assembly/sublinear_query_anchor_test.go`
