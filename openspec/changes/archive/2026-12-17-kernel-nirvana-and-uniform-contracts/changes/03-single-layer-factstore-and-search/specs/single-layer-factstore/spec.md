## ADDED Requirements

### Requirement: 6 角色零有损单层帧日志 FactStore 与掉电损坏安全 [C5]

`memory/ledger` SHALL 以单层每 `Scope` 帧日志（活动日志加只追加历史日志）直接实现 `api/durable.FactStore`，物理移除 `FileSegmentStore`/`kvOriginalStore` 多键套娃及 `RetentionWindows`/`BlobCount`/按行 `ReadSegment`；引擎 MUST 原生兑现排他目录写锁、$O(1)$ 同键幂等与异文冲突判定及 SHA-256 完整性重验、`ReadSlice` 字节区间直读、仅在目标 `Scope` 过滤帧头命中后读取正文、多级新建目录与切卷及尾截断的完整 `fsync` 屏障，且遇到中部全零帧头（后随非零字节）或损坏长度帧时 MUST 具名返回 `ErrArchiveCorrupt` 严禁截断文件。

#### Scenario: 6 角色无损兑现且新键追加与扫描零历史白读

- **WHEN** 在多休眠会话与含大体积 `history.log` 的存储根上执行原子批写、幂等/冲突核验、`ReadSlice` 分段读、`Scope` 过滤扫描、切卷收缩及中部零帧损坏重开
- **THEN** 新键追加零重扫 `history.log`、扫描零触碰休眠兄弟会话与未命中正文、中部零帧具名报 `ErrArchiveCorrupt` 且后方历史字节完好（`TestSingleLayerFactStorePreservesSixRolesWithZeroHistoryRescan`、`TestSingleLayerFactStoreRefusesConflictLegacyAndMidZeroFrameWithoutTruncating`）

### Requirement: 单次解码与大候选集扫描抗抖动有界向量检索 [C6]

`memory/search.StoreSearcher` 对接单层 `FactStore` 执行混合检索时，单次查询对每条候选事件的正文读取解码次数 MUST NOT 超过 1 次；当候选规模 $N$ 超过有界向量缓存容量 $C$ 时，连续重复查询 MUST 保持至少 $C$ 条已缓存候选的向量命中而不得发生 0% 命中率的顺序扫描全冲刷。

#### Scenario: 超容量规模连续检索保持高命中且单次解码

- **WHEN** 在候选数 $N > C$ 的单层 `FactStore` 上连续执行两次相同混合检索，并测试空/越权查询
- **THEN** 单趟每候选至多解码 1 次，第二次检索至少命中 $C$ 条缓存向量免重算 `Embed`，越权与空范围被具名拒绝或隔离（`TestStoreSearcherSingleDecodeAndScanResistantCacheHitAboveCapacity`、`TestStoreSearcherRejectsEmptyScopeAndUnauthorizedCandidates`）
