# Design: 01-factstore-and-search-purity

封闭 memory/ledger 在 history.log 静默尾截断、active.log 中部帧长越界截断与 ReadSlice 裸读无校验上的持久契约缺口并为冷休眠 Scope 索引设界；修复 memory/search 向量缓存 protected 段永久僵死、深翻页单腿硬截断及分页/重放预算整数溢出

- `01.101` 触碰集：`memory/ledger`
- `01.102` 触碰集：`memory/search`, `memory/replay`
