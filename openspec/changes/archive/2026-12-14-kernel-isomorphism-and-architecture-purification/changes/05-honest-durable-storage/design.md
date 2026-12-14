# Design: 05-honest-durable-storage

05.501 在不改动外部 YAML 配置声明面的前提下默认补齐文件 Sync + Rename/建卷 + 父目录 Sync 屏障（内部留测试注入钩子以验证顺序与故障传播）并物理删除 rustviking_kv.go；05.502 同步集成能力矩阵、部署向导与持久性定位文档（同会话在途模型流中途抢占按 S1 追问卡 2 裁定留作独立演进项）。

- `05.501` 触碰集：`memory/ledger/atomic_store_test.go`, `memory/ledger/config.go`, `memory/ledger/doc.go`, `memory/ledger/journal.go`, `memory/ledger/rustviking_kv.go`, `memory/ledger/session_journal.go`, `memory/ledger/durability_barrier_anchor_test.go`, `memory/ledger/segment_store_test.go`, `tests/integration/history/storage_capabilities_test.go`
- `05.502` 触碰集：`docs/storage-durability-positioning.md`, `examples/wechat-bot/deploy/README.md`, `examples/wechat-bot/wizard.sh`, `tests/integration/history/storage_capabilities_test.go`, `tests/integration/history/honest_durability_anchor_test.go`
