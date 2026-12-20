# fenced-commit-ledger-and-slru：01-fenced-commit-ledger-and-slru

#### Scenario: FactStore HeadersOnly 强制帧尾 CRC32C 校验、ReadSlice(limit=0) 校验与独立拷贝及 StoreSearcher >=2x maxEntries Ghost 防自踩踏 [C1]
- 当 对正文损坏但帧头合法的日志执行 HeadersOnly 扫描或幂等重试 Append、调用 ReadSlice(limit=0 或正常子切片)，以及向 StoreSearcher 连续多轮检索 >= maxEntries + 1 条固定顺序未缓存候选
- 则 HeadersOnly 与 ReadSlice(limit=0) 均检出损坏并报 durable.ErrArchiveCorrupt（绝不命中损坏帧幂等放行），ReadSlice 返回独立字节拷贝不钉死整帧底层数组，且 StoreSearcher 在第 2 轮完成候选准入使后续查询命中向量缓存

#### Scenario: 统一受围栏提交通道消除 Append+Get 双倍 I/O、单调世代盐根除检查点 ABA 吞帧复活并接通 RotateToHistory 回卷 StartFiler [C2]
- 当 delivery.Consumer 与 state.DurableCommit 在同一 Scope 经历『空待办快照 -> 待办快照 -> 结算回空态停机快照 -> 重启冷恢复』ABA 周期，以及活跃帧超过归档门槛
- 则 全部写入经 checkpoint.CommitFact 原子拿到真实 Seq/PayloadSHA256 并推进 CutSeq 与脏 Scope 集（零裸 store.Append 撕裂与零双倍 I/O），单调盐快照真实落盘使已结算投递重启 0 复活且休眠会话冷恢复 0 业务帧正文读取，达门槛自动触发 RotateToHistory 且异步 StartFiler 死代码已物理移除
