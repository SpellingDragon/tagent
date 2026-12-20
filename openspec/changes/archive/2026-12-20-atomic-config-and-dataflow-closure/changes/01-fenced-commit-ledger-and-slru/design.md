# Design: 01-fenced-commit-ledger-and-slru

补齐 memory/ledger HeadersOnly 帧尾 CRC32C 与 ReadSlice(limit=0) 校验及独立切片拷贝、新增 AppendCommitted 直接填回已分配帧头消除双倍 I/O（保持 FactStore.Append 原签名不变）；将 memory/search StoreSearcher 的 seenOrder Ghost 容量扩至 >=2x maxEntries 消除锁步自踩踏；在 runtime/checkpoint 建立统一受围栏提交通道与单调世代盐快照根除 ABA 吞帧复活，接通 RotateToHistory 门槛归档并回卷异步 StartFiler，将 delivery.Consumer 与 state.DurableCommit 收归围栏提交

- `01.101` 触碰集：`api/durable`, `api/event`, `memory/ledger`, `memory/replay`, `memory/search`
- `01.102` 触碰集：`runtime/checkpoint`, `runtime/delivery`, `runtime/query`, `runtime/state`
