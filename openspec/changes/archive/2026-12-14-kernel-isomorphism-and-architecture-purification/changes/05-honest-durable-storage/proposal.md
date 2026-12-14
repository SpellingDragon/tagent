# Proposal: 05-honest-durable-storage

## Why

M5: 持久存储掉电目录 fsync 屏障与伪生产单键桥清理：在持久日志与会话日志的新建卷及原子替换路径补齐父目录 fsync 掉电持久化屏障，并物理移除单键 CLI 子进程版 rustviking_kv 及其残留引用

## What Changes

- `05.501`：在 memory/ledger/journal.go 与 session_journal.go 的新建文件及三处 os.Rename 后补齐父目录 Sync() 屏障（含可测故障注入钩子），并物理删除 rustviking_kv.go、config.go/doc.go 中的 StorageFile/RustVikingBinary/RustVikingConfig/ErrRustVikingMissing 分支及关联单键 CLI 测试桩
- `05.502`：同步更新存储能力集成测试、docs/storage-durability-positioning.md 与 wechat-bot 部署向导，移除单键 CLI 版 rustviking 陈述并锁定掉电目录 fsync 与多键原子批写能力契约

## 边界与依赖

- 依赖：01-unidirectional-layers-and-state-ownership#01.101
- 被依赖方：03-sublinear-query-and-bounded-search、06-coherence-and-ratchet-closure
- 接口面：memory/ledger.OpenTier / memory/ledger.AtomicStore
- 禁止：禁止复活已下线的顶层 memory.fsync 外部 YAML 键、禁止保留单键非原子的 CLI 子进程存储后端、禁止静默吞没父目录 Sync 错误
