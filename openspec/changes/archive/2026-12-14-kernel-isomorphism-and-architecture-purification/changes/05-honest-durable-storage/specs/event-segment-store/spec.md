## ADDED Requirements

### Requirement: 持久日志建卷与原子替换的父目录 fsync 屏障及原子后端纯化 [C10] [C11]

持久日志引擎在创建新段文件以及完成文件 `Sync` 与 `os.Rename` 原子替换后 SHALL 对所在父目录执行 `Sync` 目录项持久化屏障，并在目录同步失败时将错误上浮给调用方；在册持久后端 MUST 全部原生支持多键原子批写，单键 CLI 子进程桥 `rustviking` MUST 物理移除并在 `OpenTier` 具名拒绝。

#### Scenario: 提交建卷与切卷刷写父目录且拒绝已移除后端

- **WHEN** 通过 `OpenTier` 执行多键批写触发新建日志或快照 `Rename` 替换，或请求打开 `rustviking` 存储类型
- **THEN** 父目录 `Sync` 在建卷与 `Rename` 后按序执行（注入目录同步错误时具名失败且不损坏既有完整帧），多键批写原子落盘，且 `rustviking` 请求被具名拒绝（`TestJournalCommitAndRenameFsyncParentDirectoryAndAtomicBatch`、`TestOpenTierRefusesRemovedRustVikingBackendAndPropagatesDirSyncError`）

#### Scenario: 在册持久能力矩阵全量满足多键原子与掉电屏障

- **WHEN** 运行历史存储能力集成测试并核验持久性定位文档与部署脚本
- **THEN** 所有在册持久后端均满足原子批写与父目录同步语义，部署脚本与文档零残留 `rustviking` 单键 CLI 后端配置（`TestRegisteredPersistentBackendsGuaranteeAtomicBatchAndDirSync`、`TestStorageCapabilitiesExcludeRemovedSingleKeyCLIBridge`）
