# Proposal: 03-single-layer-factstore-and-search

## Why

M3: 剥除双层存储套娃——6 角色零有损单层 FactStore 与抗抖动单次解码检索：物理删除 FileSegmentStore 与 kvOriginalStore 多键套娃及 3 个零调用死结构，落地每 Scope 单层帧日志 FactStore（完整承接 6 项生产角色、全目录树 fsync 与中部损坏零截断），并将 memory/replay 与 StoreSearcher 对齐至单次解码与扫描抗抖动有界向量缓存

## What Changes

- `03.301`：剥除 memory/ledger 的 FileSegmentStore、kvOriginalStore 多键套娃与 RetentionWindows/BlobCount/按行 ReadSegment 死结构，落地每 Scope 单层紧凑帧日志 FactStore（含内存档 MemoryFactStore），兑现全部 6 项生产角色、新建多级祖先目录与切卷/截断全路径 fsync、无界内存正文缓存清零以及中部零帧头/坏长帧零截断具名报损
- `03.302`：将 memory、memory/replay、memory/search 与 memory/embedder 对齐至单层 FactStore 契约，消除 StoreSearcher 单次检索对同一候选的 3 倍重复读取解码，并为有界向量缓存引入扫描抗抖动保留策略以彻底解决 N>cap 顺序扫描 0% 命中率退化

## 边界与依赖

- 依赖：02-uniform-core-contracts#02.201
- 被依赖方：04-isomorphic-agent-and-tools、05-core-and-feature-modules-reassembly
- 接口面：memory/ledger.OpenFactStore / memory/ledger.OpenTier / memory/search.NewStoreSearcher
- 禁止：禁止把单条事实拆成多个 KV 键二次封装、禁止新键提交回退全扫 history.log、禁止跨休眠 Scope 零范围通扫白读正文、禁止中部零帧头/坏长帧静默 Truncate、禁止无界内存缓存全部已提交正文
