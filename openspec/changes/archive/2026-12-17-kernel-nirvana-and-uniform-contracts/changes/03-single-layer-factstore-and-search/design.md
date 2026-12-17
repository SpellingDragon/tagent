# Design: 03-single-layer-factstore-and-search

03.301 在 02.201 冻结 api/durable.FactStore 后率先落地单层 memory/ledger 引擎（同步清理 tier_facts_test.go 对 runtime/task 的旧测试导入并适配 memory 根包引用）；03.302 随即升级 memory、memory/replay、memory/search 与 memory/embedder，为 02.202 通用检查点协调器提供纯净存储底座。

- `03.301` 触碰集：`memory/doc.go`, `memory/event_body.go`, `memory/event_body_test.go`, `memory/ledger`, `memory/ledger/config.go`, `memory/ledger/single_layer_factstore_anchor_test.go`, `memory/partition.go`, `memory/partition_test.go`, `memory/query_events.go`, `memory/recall.go`, `memory/replay.go`
- `03.302` 触碰集：`memory`, `memory/embedder`, `memory/replay`, `memory/search`, `memory/search/scan_resistant_search_anchor_test.go`, `memory/search/store_searcher.go`
