# Proposal: 01-fenced-commit-ledger-and-slru

## Why

M1: 受围栏事实提交通道、单调世代盐检查点与存储/检索边界封口：补齐 memory/ledger HeadersOnly 帧尾 CRC32C 与 ReadSlice(limit=0) 校验及独立切片拷贝、新增 AppendCommitted 直接填回已分配帧头消除双倍 I/O（保持 FactStore.Append 原签名不变）；将 memory/search StoreSearcher 的 seenOrder Ghost 容量扩至 >=2x maxEntries 消除锁步自踩踏；在 runtime/checkpoint 建立统一受围栏提交通道与单调世代盐快照根除 ABA 吞帧复活，接通 RotateToHistory 门槛归档并回卷异步 StartFiler，将 delivery.Consumer 与 state.DurableCommit 收归围栏提交

## What Changes

- `01.101`：在 memory/ledger 中为 scanLogHeaders 与 Scan(HeadersOnly: true) 补齐帧尾 CRC32C 完整性校验（阻断正文损坏帧在幂等重试 Append 时命中内存索引放行）、修复 ReadSlice 在 limit==0 时跳过帧校验的短路漏洞并返回独立字节拷贝解除底层大数组钉死、保持 durable.FactStore.Append(ctx, records...) error 原签名稳定并新增非破坏性方法/扩展接口 AppendCommitted 返回已分配 FactHeader{Seq, PayloadSHA256}；在 memory/search.StoreSearcher 中将 seenOrder Ghost 观测窗口容量扩至 >= 2x maxEntries 根除未缓存候选 >= maxEntries+1 时的锁步自踩踏 0% 准入率；同步清理 api/event/checkpoint.go 与 memory/replay/replay_budget.go 中零生产调用的死函数/方法 parseCheckpointOffset、noteRecovery 与 (ReplayProjection).ConsumedKeys
- `01.102`：在 runtime/checkpoint.Consumer 建立统一受围栏提交口 CommitFact（同一 Scope 锁内原子执行 FactStore.Append 获取真实 Seq/PayloadSHA256、ApplyFact 推进消费者水位与脏/活跃 Scope 集，消除 Append+Get 双倍 I/O），为 checkpointRecord 的 EventID 加入单调递增快照世代序号根除 ABA 幂等丢帧复活，在快照推进 minCutSeq 达确定性活跃帧门槛时调用 FactStore.RotateToHistory 归档旧帧并物理删除 0 调用的 StartFiler/RequestSessionCheckpoint；将 runtime/delivery.Consumer 与 runtime/state.DurableCommit 全部改接受围栏提交口（消除无锁先 Append 后改 obligations 的并发撕裂）；同步清理 runtime/state 中零调用的 (*DurableCommit).TaskIDs/(*MemoryStore).Refused 以及 runtime/query 中零调用的 (InventoryView).Counts（含伴生 InventoryCounts）、(*Inventory).Attention 与 (DetailState).AttentionPhase

## 边界与依赖

- 依赖：无
- 被依赖方：无
- 接口面：memory/ledger.{OpenTier,Append,AppendCommitted,ReadSlice,Scan,RotateToHistory}；memory/search.{StoreSearcher,Search}；runtime/checkpoint.{Consumer,CommitFact,CheckpointScope,RestoreAll}；runtime/delivery.Consumer；runtime/state.DurableCommit
- 禁止：禁止任何消费者绕过围栏裸调 FactStore.Append；禁止破坏性改动 durable.FactStore.Append 原签名；禁止 ReadSlice 返回钉死整帧底层数组的子切片；禁止保留 0 调用的 StartFiler 异步队列
