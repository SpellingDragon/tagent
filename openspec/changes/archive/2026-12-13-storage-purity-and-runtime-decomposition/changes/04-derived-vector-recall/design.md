# Design: 04-derived-vector-recall

以 (EventID, textSHA256) 为键在内存复用已提交不可变事件向量；Search 入口按当前 source.Reference 存活集即时剔除失效项。

- `04.401` 触碰集：`memory/search/store_searcher.go`, `memory/search/fusion_test.go`
- `04.402` 触碰集：`memory/search/store_searcher.go`, `memory/search/fusion_test.go`
