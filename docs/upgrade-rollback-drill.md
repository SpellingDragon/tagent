# 升级 / 回滚演练口径

> 本篇原为 inbox-v1 时代的运维 runbook（spill 遗留、目录锁、分区预检等）。该生产实现已由 runtime-architecture-convergence 移除：交付与恢复责任现全部落在事实链上（owed 记账、重启补交、config_change 控制流水），独立的 inbox/锁/指纹机制面不复存在。历史原文见 git。governance 演练引用本页时，按下面的口径记录。

## 一条升级/回滚演练必须记录什么

| 项 | 判据 |
|---|---|
| 运维可观测符号与只读诊断 | 真实错误串/具名错误值；定位只用「文件 + 符号」，不写行号；先给出不改状态就能回答问题的动作 |
| 纠正措施 | 显式、可审计；禁止隐式改写历史数据 |
| 佐证 | 具名测试（崩溃窗口/并发/重启各至少一腿），非人工 PASS |
| 回滚前提 | 存在未结清义务（如 owed）时拒绝降级，排空为 0 方可。**存储布局是第二条边界**：本构建只服务会话 WAL 布局（每会话一份活动 WAL 与一份历史日志，框架范围一份独立 WAL），旧共享根（`<root>/kv/`、`journal/segments/`、`journal/shard_*.json`）以 `ErrJournalLegacyLayout` 具名拒开——不迁移、不清空、不双写；反向同样成立，退回旧构建读本变更写下的根时它认不出会话布局。故回滚前提是「这份根不承载必须保留的历史」，否则不得回滚；演练须记下哪些键会因此读不到。**第三条边界是切面可读性**：旧构建恢复本变更写下的多 agent 共享 session 切面时，压缩切片的 agent 归属多义，它以 `ErrCheckpointUnreadable` 具名拒 boot 且不猜 agent；处置是保留数据、隔离那枚 checkpoint 后全量重放，演练须把这一步写进回退清单 |

## 现行演练与 03.301 API 升级

跨重启补交：进程在结果产生后、投递确认前被杀，重启后 owed 记账驱动补交恰一次（`tests/integration/host/entry_delivery_owed_test.go`）。配置热换与回退：发布换代在途请求保旧视图、失败不换代不落事实（`tests/integration/host/` 的 reload 族锚）。会话布局的回退演练：在一个只含新布局的根上促成一次 WAL 替换（折叠判定或折叠产物落链请求的会话切面；进程关闭落的是框架切点，不触发会话 WAL 替换）后，① 用当前构建重开，被移出的原文仍按身份读回原字节与原提交序（`TestSessionWALSwitchKeepsOneActiveFile`、`TestSessionHistoryReadPreservesFacts`），缺帧与坏帧分别答 `ErrArchiveMissing`／`ErrArchiveCorrupt` 而不伪装成不存在（`TestSessionHistoryMissingAndCorruptAreDistinct`、`TestSessionNavigationDamageIsNotAbsence`）；② 在同一根内手工造一个 `kv/` 目录再重开，期望具名 `ErrJournalLegacyLayout` 拒开且**原目录一字节不动**（`TestSessionWALRejectsLegacyRoot`）——这是边界实测：本构建没有迁移或折回工具，处置只有「清空旧数据并指向新根」。**多 agent 切面的回退演练**：让两个 agent 共享一个 session 并各落自己的切面后，用不认切片 `agent` 的旧读取方重开，期望得到具名 `ErrCheckpointUnreadable` 而不是某个 agent 的猜读；按处置把该枚 checkpoint 移出该根后重开，全量索引回放恢复两会话事实，演练记录写明被隔离的切面与重放耗时。
03.301 将 `features/rl.FactReader.SessionFacts(addr) []event.Event` 改为 `SessionFacts(ctx, addr) ([]event.Event, error)`，随实现生效；`ChainExporter.Export` 签名与输出不变，但实现、生产调用、测试替身和示例须同批迁移，不留旧签名或双 reader。触发：依赖构建含 03.301，或跨档读遇 `ErrArchiveMissing`/`ErrArchiveCorrupt`/取消/超时；错误必须原样上返，禁止吞错或以空/部分事实冒充成功。消费者：`features/rl/export_chain.go`、`features/rl/export_chain_test.go`、`tests/integration/learning/{chain_export,scenario10,event_integrity}_test.go`、`examples/contract/features_rl/FactReader_example.go`、`examples/wechat-bot/smoke_data_test.go`。迁移：接口与全部实现加 ctx/error；assembly durable adapter 经 `EachSessionFact` 枚举身份、正文只走 `GetEvent`；exporter 先处理错误再遍历；生成文档同步。自查：`rg -n 'rl\.FactReader|NewChainExporter' --glob '*.go'`、`rg -n 'SessionFacts\(addr event\.Address\) \[\]event\.Event' features/rl examples/contract/features_rl`、`go test ./features/rl ./assembly ./tests/integration/learning -count=1`。`state.MemoryStore` 新增内部 handover 方法 `AcceptNoticeClaimed(ctx, notice) (state.WorkSeat, error)`，返回实际认领的站点与序列；重放仅认领原站点仍 pending 的条目，已认领或已消费返回 `ErrClaimConflict`。`state.Store` 公共接口与外部 `AcceptNotice` 语义均不变。
