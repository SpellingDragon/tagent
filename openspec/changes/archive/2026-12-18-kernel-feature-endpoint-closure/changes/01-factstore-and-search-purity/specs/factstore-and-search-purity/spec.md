# factstore-and-search-purity：01-factstore-and-search-purity

#### Scenario: 单层 FactStore 封存 history.log 零静默截断、ReadSlice 强制帧级校验与冷 Scope 索引有界驻留 [C1]
- 当 打开含短尾或全零尾块的已归档 history.log、打开中部帧长膨胀越界的 active.log、经 ReadSlice 读取损坏帧字节以及在有界容量下遍历大量休眠 Scope
- 则 history.log 与中部帧长损坏一律具名返回 ErrArchiveCorrupt 且零字节截断，ReadSlice 校验所属帧 CRC32C 与 PayloadSHA256 拒绝脏字节穿透，冷休眠 Scope 帧头索引按上限淘汰且再次访问无损重装

#### Scenario: StoreSearcher 双段 SLRU 向量缓存冷 protected 降级淘汰、深翻页动态召回与预算溢出钳制 [C2]
- 当 在向量缓存填满后切换会话或时间窗工作集进行多轮检索、发起 Limit > 20 或深游标翻页检索、以及传入超大分页 Limit 与超大重放 Token 预算
- 则 冷 protected 向量随新热候选晋升正常降级淘汰而不锁死 99.9% 容量，深翻页与 Limit > 20 不被硬常数 20 截断，极大 Limit 与极大预算安全钳制零 panic 零静默空返
