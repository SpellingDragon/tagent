verifier: 独立只读 S5，≠实施者，未参与实施。
scope: C1–C12；归属、原子性、消费者状态、恢复副作用、导航计数、授权、成本及旧根拒绝。
inputs: R=/Users/pengweiye/Documents/codes/tagent-recovery-archive；已审指定规划、台账/red、GLOSSARY、8 个测试、现主 spec 及相关生产源码。
not-given: 中止复审无结论；无生产实现绿证；未改文件、运行测试或访问真实数据。
commands:
- `wc -l 指定8个测试文件`（exit=0）。
- `git -C "$R" status --short`（exit=0）。
- 其余仅 Read/Grep。
audit-envelope: changed=规划/GLOSSARY/8测试; invariants=C1–C12; exclusions=旧根迁移、真实数据、共享manifest优化、整体Host性能、提交/推送/归档; probe-budget=每不变量≤3; stop=归属不可接线、锚不可证或红证非行为失败。
frontier: 非空，四组 blocker，详见原报告。
verdict: 不放行。
observations: 单会话 AtomicStore 原子承诺仍明确保留；RequiredFacts 仅扩展 snapshotter，非新挂点；旧根夹具已冻结为 hex；各 red 均为行为失败。已列 MODIFIED/REMOVED 标题均与现主 spec 一致。
convergence: envelope-covered=yes;prior-root-causes=open;frontier=open;observations=disposed

## 原报告原文

verifier: 独立只读 S5，≠实施者，未参与实施。
scope: C1–C12；归属、原子性、消费者状态、恢复副作用、导航计数、授权、成本及旧根拒绝。
inputs: R=/Users/pengweiye/Documents/codes/tagent-recovery-archive；已审指定规划、台账/red、GLOSSARY、8 个测试、现主 spec 及相关生产源码。
not-given: 中止复审无结论；无生产实现绿证；未改文件、运行测试或访问真实数据。
commands: `wc -l <8测试>` exit=0；`git -C "$R" status --short` exit=0；其余仅 Read/Grep。
audit-envelope: changed=规划/GLOSSARY/8测试；invariants=C1–C12；exclusions=旧根迁移、真实数据、共享manifest优化、整体Host性能、提交/推送/归档；probe-budget=每不变量≤3；stop=归属不可接线、锚不可证或红证非行为失败。
frontier:
- invariant=C1/C4/C9；counterexample=`R/api/durable/fact_log.go:36-43`固定无 owner 的 `Put`，`R/runtime/state/durable.go:727,857,900,997,1031`均经它写入，任务白名单却未含该接口及全部实现；root=仅改 `TierFacts`/`Batch` 无法把 `Spec.Source` 送到 WAL；close=冻结经既有 FactLog 传递归属的方案，登记全部调用方/实现，并验任务 Source 与全局零 owner。
- invariant=C6/C7/C10/C11；counterexample=C6 锚只解析 payload、读取尚未收缩的事件（`R/assembly/host_delivery_checkpoint_test.go:178-229`）；C7 锚使用旧 archive helper、直调 `sealSegment`（`R/memory/ledger/archive_read_test.go:23-112`）；C10 仅单代单点计数（同文件159-171）；C11 未重开、未测跨会话同 ID/冲突/计数（`R/memory/ledger/session_journal_test.go:106-130`）；root=验收锚与所证机制脱节；close=真实 CommitFact→RequiredFacts→收缩/替换→重开链，注入各切换故障，并做历史倍增成本对照及全局重复、计数、分页校验。
- invariant=C5/C12；counterexample=`TestUnscopedDeliveryUsesOneOwner` 在多候选时仍要求一个 owner（`R/assembly/host_delivery_checkpoint_test.go:99-125`），与规格的具名拒绝相反；恢复锚只验“尚未调度”，不验完成后续投（同文件81-96）；close=在受理边界覆盖唯一/多/零候选，并验恢复前发送0次、完成后同一身份仅1次。
- invariant=C2/C4/C6；counterexample=现主 `session-checkpoint-material/spec.md:6-8` 仍限定任务/邮箱 run 切片及 run-only quiet，`event-segment-store/spec.md:356-364` 仍承诺 pin 恢复；root=delta 未清理冲突旧义务；close=补对应 MODIFIED/REMOVED，保留仍有效条款。
observations: 单会话 AtomicStore 原子承诺仍明确保留；RequiredFacts 仅扩展 snapshotter，非新挂点；旧根夹具已冻结为 hex（`session_journal_test.go:132-160`）；各 red 均为行为失败。已列 MODIFIED/REMOVED 标题均与现主 spec 一致。
convergence: envelope-covered=yes;prior-root-causes=open;frontier=open;observations=disposed
verdict: 不放行
