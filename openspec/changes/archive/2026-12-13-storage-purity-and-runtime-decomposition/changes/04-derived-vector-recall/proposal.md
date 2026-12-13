# Proposal: 04-derived-vector-recall

## Why

M4: 混合检索 vectorLeg 纯内存派生向量缓存：在 StoreSearcher 内建立以存活不可变事件引用和文本摘要为权威的纯内存派生向量缓存，消除重复查询全量重算并严守分区授权

## What Changes

- `04.401`：在 StoreSearcher 内实现并发安全的 (EventID, textSHA256) 纯内存派生向量缓存，保持 Embedder 故障关键词降级
- `04.402`：补齐事件退出 source.Reference 时的缓存失效剔除、文本摘要变化重算与跨分区授权隔离校验

## 边界与依赖

- 依赖：无
- 被依赖方：06-coherence-and-contract-sync
- 接口面：memory/search.NewStoreSearcher / StoreSearcher.Search
- 禁止：禁止落盘第二真相向量文件、禁止缓存 Embed 失败或空向量、禁止跨未授权分区泄露缓存向量
