# 持久存储的耐久定位与能力契约

> 本文记录当前在册存储后端的真实持久语义、原子批写契约与条件边界；架构总览见 [docs/wiki/README.md](wiki/README.md#当前架构速览) 与 [docs/wiki/memory/memory-architecture.md](wiki/memory/memory-architecture.md)。

## 在册后端与能力矩阵

| 后端名（`memory.type`） | 实现映射 | `Durable` | `AtomicBatch` | 恢复与拒绝语义 |
|---|---|---|---|---|
| `journal`（`StorageJournal`） | 按作用域拆分的追加帧日志 | `true` | `true` | CRC32C 校验完整帧，尾残段截断，坏帧报 `ErrJournalCorrupt` |
| `localfile`（`StorageLocalFile`） | 同上日志引擎（兼容命名） | `true` | `true` | 拒开旧分片快照根（`ErrJournalLegacyLayout`），与 `journal` 同契约 |
| `memory`（`StorageMemory`） | 进程内键值视图 | `false` | `true` | 仅保进程内原子批写，声明无跨进程恢复能力 |

- **拒绝已移除后端**：未在册或已下线的后端名（如 `"file"` 等单键外部子进程桥）在 `memory/ledger/config.go` 的 `OpenTier` / `OpenAtomicStore` 阶段具名返回 `ErrUnknownTier` 拒绝。
- **写权独占约束**：带写权的持久开启通过根写锁文件互斥协调（`ErrRootWriteLocked`），跨进程不混写同一存储根。

## 多键原子批写与父目录 fsync 屏障

1. **多键原子批写（`AtomicBatch=true`）**：`memory/ledger/atomic_store.go` 的 `Commit` 将同作用域单批次 `Puts` 与 `Deletes` 编码为带长度头和 CRC32C 校验和的单帧追加写入 `memory/ledger/journal.go`，实现全有或全无原子落盘；派生索引按批维护并在缺失或校验异常时从日志重述。
2. **文件 `Sync()` 与新建/替换父目录 `Sync()` 屏障**：提交确认与会话切卷均执行文件 `Sync()`；新建日志、历史日志（`history.log`）与派生索引文件后，以及三处 `os.Rename` 原子替换（`memory/ledger/journal.go` 槽表与行索引替换、`memory/ledger/session_journal.go` 会话 WAL 切卷）后，均对所在父目录执行 `Sync()` 目录项持久化屏障。
3. **同步错误具名上浮**：文件或父目录 `Sync()` 失败时封装 `ErrJournalBarrier` / `ErrCommitUncertain` 如实上浮给调用方，不发布半成品实例且不静默吞没。

## 条件边界与配置约束

- **操作系统与存储介质前提**：本屏障提供的崩溃与掉电持久化保证有界，依赖底层操作系统内核、文件系统挂载选项及存储介质忠实履行 `fsync` 与目录 `Sync()` 契约（硬件缓存丢写或挂载禁用刷盘超出软件层保证边界）。
- **无外部刷盘旋钮**：配置面已清理并禁止复活顶层 `memory.fsync` 等无效开关；在册持久后端默认且始终开启文件与父目录同步屏障。
- **验证真源与权威规格**：能力矩阵与屏障契约由 `tests/integration/history/storage_capabilities_test.go` 与 `openspec/specs/event-segment-store/spec.md` 持续校验。
- **已知独立演进项**：同会话在途模型流的中途抢占保留为独立后续演进项，不在本持久化定位面耦合处理。
