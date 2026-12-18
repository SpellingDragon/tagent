# Proposal: 01-factstore-and-search-purity

## Why

M1: 单层 FactStore 损坏校验封口与 StoreSearcher 双段 SLRU 抗僵死收口：封闭 memory/ledger 在 history.log 静默尾截断、active.log 中部帧长越界截断与 ReadSlice 裸读无校验上的持久契约缺口并为冷休眠 Scope 索引设界；修复 memory/search 向量缓存 protected 段永久僵死、深翻页单腿硬截断及分页/重放预算整数溢出

## What Changes

- `01.101`：禁止 memory/ledger 对已封存 history.log 执行 truncateTail（短尾或零帧一律报 ErrArchiveCorrupt），收紧 active.log 半帧截断仅限真实文件尾残，为 ReadSlice 补齐所属帧 CRC32C 与 PayloadSHA256 校验，并为冷休眠 Scope 帧头索引增加有界驻留淘汰
- `01.102`：将 memory/search 向量缓存升级为支持冷 protected 条目降级回 probation 的双段有界 SLRU（消除工作集切换后 99.9% 容量僵死与前端候选饿死），使双腿 TopK 随翻页窗口 offset+limit 动态扩展，并钳制 StoreSearcher.page 与 memory/replay 预算乘法的整数溢出

## 边界与依赖

- 依赖：无
- 被依赖方：02-checkpoint-fence-and-approval-scope、03-three-hooks-modules-and-zero-compat-config、04-isomorphic-agent-and-subagent-endpoint、05-zero-compat-assembly-and-host-closure
- 接口面：memory/ledger.OpenFactStore / FactStore.ReadSlice / memory/search.StoreSearcher / memory/replay.ReplayProjection
- 禁止：禁止新增 api/durable 接口方法造成多余抽象、禁止对已归档 history.log 执行任何静默 Truncate、禁止保留无降级路径的锁死 protected 向量槽
