# Proposal: 01-scoped-storage-and-lazy-boot

## Why

M1: 存储范围纯化、历史流式定点读与冷启动惰性打开热 WAL：按 durable.Scope 隔离存储读写与热索引尾扫描、流式定点读历史且中间损坏零截断、冷启动按框架切点水位跳过静态休眠会话 WAL

## What Changes

- `01.101`：改造 openSessionHistory 为纯 os.Stat 零字节探测并守卫 walk.damage != nil 零截断返回 ErrArchiveCorrupt，将 session_navigation 改为流式帧偏移索引加 ReadAt 单帧定点读
- `01.102`：为 ledger.Fetch 增补 Owner durable.Scope 并将 FileSegmentStore 判重、修复、点读与单会话热索引尾扫描及 unanswered_chain 彻底 Scope 化
- `01.103`：在 framework 检查点记录已覆盖会话热 WAL 字节水位，实现冷启动跳过静态休眠会话热 WAL 打开并在首次会话访问时经幂等恢复门按需恢复

## 边界与依赖

- 依赖：无
- 被依赖方：05-assembly-subsystem-extraction
- 接口面：memory/ledger.OpenTier / FileSegmentStore.CommitFact / assembly.Assemble
- 禁止：禁止跨会话范围盲扫兄弟会话日志、禁止在中间帧损坏时截断 history.log、禁止 memory/ledger 反向导入 assembly
