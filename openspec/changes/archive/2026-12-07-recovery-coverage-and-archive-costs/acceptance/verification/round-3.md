verifier: 独立只读 S5，≠实施者，未参与实施。
scope: 裁定 recovery-coverage-and-archive-costs 会话 WAL 与消费者检查点规划能否进入生产实现。
inputs: 变更目录全部产物（含 round-1/2）；根 GLOSSARY；主 spec 七份；指定八份测试；生产源 fact_log.go、runtime/state/{durable,checkpoint}.go、task/{checkpoint,approval/attention_log}.go、assembly/{commit,checkpoint,host_delivery_checkpoint,host_delivery,host}.go、ledger/{atomic_store,tier_facts,segment_store,config,journal_kv}.go、governance/denial.go。
not-given: 未运行测试或校验脚本；无生产绿证；C7/C8/C11 为 pending 无红证；未访问真实数据与冻结归档。
commands:
- git status --short && git log --oneline -15 → exit=0
- git diff --stat && git diff --name-only a92f245b..HEAD（空：生产代码零改动）→ exit=0
- git diff 六份已跟踪测试文件 → exit=0
- grep -c '"Action":"fail"' recovery-repeat.txt → 31（30 用例级＋1 包级），pass=0 → exit=0
- grep 非测试 FactLog.Put 调用（4 处）、RequiredFacts（仅测试名）、五份主 spec Requirement 标题 → exit=0

audit-envelope: changed=规划/GLOSSARY/8 测试； invariants=归属先于落盘、单会话原子、切片与恢复时序、有效事件与安全替换、恢复无副作用、EventID 定位与计数、跨会话义务、查询授权、生命周期成本、旧根拒绝； exclusions=真实数据、旧根迁移、共享 manifest 优化、整体 Host 性能、提交/推送/归档； probe-budget=每不变量≤3、同根因合并； stop=归属不可接线、锚与机制脱节、红证非行为失败
frontier: 非空
- invariant=类型化归属先于落盘；counterexample=assembly/commit.go:360、runtime/task/approval/attention_log.go:69,301、features/evolution/governance/denial.go:593 为生产 FactLog.Put 调用方，测试假实现 host_delivery_test.go:1149、denial_test.go:27,343、event_integrity_test.go:638,2933、delegation_lineage_record_test.go:143、durable_test.go:1023,1593；01.101 写面仅四文件（01/tasks.md:4），签名一改即编译失败，orchestration/spec.md:15,20 禁扩白名单；root=round-2“登记全部调用方/实现并验全局零 owner”未完成；close=三处全局写入方以零 owner 入写面，假实现同批列入，补“配置/治理写入落全局范围不进会话 WAL”一锚。
- invariant=有效事件与安全替换、生命周期成本；counterexample=C7 锚 archive_read_test.go:87-109 仍用旧 helper、裸 Batch 假 checkpoint 键、仅注入归档段已存在、同实例读；C10 锚 ：170-187 只量旧 locator 索引字节、无 A/B、不量提交/维护/重开；C6 锚 checkpoint_real_test.go:590-619 无收缩/替换，其红 ：612 与 C2 同根因，03.303 修复后即绿而不需保留逻辑；root=锚测旧 helper 或所证为 C2 机制；close=三锚改为真实 CommitFact→RequiredFacts→收缩/替换→独立重开链，注入确认/写入/fsync/rename/目录同步故障，A 固定工作量对 B 历史倍增并量字节、段打开、常驻。
- invariant=跨会话义务、恢复时序；counterexample=host_delivery_checkpoint_test.go:100-129 两子测试共用同一 newHost()，Host 无绑定表（host.go:176-216），deliverySliceOf 为 (Host,addr) 纯函数（host_delivery_checkpoint.go:206-296）：multiple 要求 (agent-a,shared) 报错、one 要求同地址成功，自相矛盾；检查在切片面而非“受理边界”，零候选缺；正锚 host_delivery_test.go:796-840 基线即绿，:832 瞬时采 ==1 不验终值；root=锚未建立候选集；close=显式构造一/二/零绑定经真实受理路径验证唯一归一与具名拒绝，恢复锚断言完成前 0、稳定后恰 1。
- invariant=EventID 定位与计数不分叉；counterexample=segment_store.go:537-540、:552-554 把索引不可解析与窗口元缺失答成缺席；session_journal_test.go:106-155 只提交输入事件，未测其所附“同 agent 两会话同序号 checkpoint”；C8 锚 archive_read_test.go:121-139 坏的是段文件非导航条目；design.md:103 自认未决；root=导航三态规则与撞键无锚；close=冻结“导航缺/坏→具名重建或缺失，不答不存在”并立锚，补同 agent 两会话同水位各落 checkpoint 后重开锚。

observations: 包络外：migrate.go:95-164、scripts/fold-cold-root、scripts/recover-kv 直接构造 Batch/Fetch，签名变更后编译破坏且无写面归属；生产残留 Pins/pinFact（host_delivery_checkpoint.go:371-377、run.go:2410）与 quiet 标记（checkpoint.go:417-431）仅靠 04.403 兜底；C4 锚用内存假 log（durable_test.go:40）；同名 session 不同 agent 无 ledger 级隔离锚。
convergence: envelope-covered=yes;prior-root-causes=open;frontier=open;observations=disposed
verdict: 不放行

questions:
- Q1: 否。接口面已冻结（fact_log.go:38、atomic_store.go:36-41、tier_facts.go:31-33、durable.go:727,857,900,997,1031），但 durable.go 外三处生产调用方与全部测试假实现未登记（frontier-1）。
- Q2: 设计成立（design.md:37-38 取代 checkpoint.go:476-477 分区槽位键），但撞键与导航缺/坏均无锚（frontier-4）。
- Q3: 是。仅扩展 sessionSnapshotter（runtime/state/checkpoint.go:107-109），RequiredFacts 在 Go 树尚不存在，无新挂点或第二管理器。
- Q4: 否。多候选拒绝有红；唯一与多候选共用同一 Host 不可区分，零候选缺，正锚不验终值（frontier-3）。
- Q5: 否。C6 无收缩/替换且与 C2 同根因；C7 仍测旧 helper、单故障、同实例读；C10 只量旧 locator、无 A/B（frontier-2）。
- Q6: 是。夹具为冻结 v2 帧（session_journal_test.go:158-187），断言具名拒绝＋摘要不变；pin 已 REMOVED（01/spec:99-105），run-only quiet 与旧根只读兼容由 MODIFIED 清除（02/spec:5-7、03/hot-log-bounds:27-29）；delta 标题全部对得上。
- Q7: 是。真实 CommitFact 落 3/4 键后 uncertain，Close 后独立重开，基线暴露半条事实（atomic_store_test.go:403-446）；未覆盖“后续提交不带出残键”。
