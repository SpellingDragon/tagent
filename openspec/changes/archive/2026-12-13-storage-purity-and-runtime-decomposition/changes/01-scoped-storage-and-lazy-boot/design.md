# Design: 01-scoped-storage-and-lazy-boot

openSessionHistory 仅 os.Stat 探测存在性，historyNavigation 流式构建帧偏移索引并通过 ReadAt 定点读帧；冷启动按框架切点二元字节水位跳过静态休眠会话。

- `01.101` 触碰集：`memory/ledger/config.go`, `memory/ledger/session_journal.go`, `memory/ledger/session_navigation.go`, `memory/ledger/session_navigation_test.go`, `memory/ledger/tier_facts.go`
- `01.102` 触碰集：`memory/ledger/atomic_store.go`, `memory/ledger/journal_kv.go`, `memory/ledger/kv_original_store.go`, `memory/ledger/rustviking_kv.go`, `memory/ledger/segment_store.go`, `memory/ledger/session_journal.go`, `assembly/unanswered_chain.go`
- `01.103` 触碰集：`assembly/checkpoint.go`, `assembly/invoke.go`, `assembly/lazy_session.go`, `assembly/lazy_session_test.go`, `assembly/run.go`, `assembly/run_test.go`, `memory/ledger/session_journal.go`
