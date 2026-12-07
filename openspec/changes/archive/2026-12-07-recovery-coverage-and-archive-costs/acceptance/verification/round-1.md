verifier: 独立只读 S5，且≠实施者。
scope: C1–C11 及会话归属、原子提交、消费者状态、有效事件、恢复时序、全局状态、历史定位、授权、生命周期成本和旧根拒绝。
inputs: 变更目录全部 proposal/design/tasks/specs、acceptance 台账与原始红证、根 GLOSSARY，以及相关生产源码和登记测试。
not-given: 生产实现及未来测试绿证尚不存在；未访问真实运行数据，未执行测试、结构校验脚本或任何写盘。
commands:
- 目录 `ls`（exit=0）。
- `git status --short && wc -l recovery-repeat.txt`（exit=0）。
- 测试与红证 `stat`（exit=0）。
frontier: 非空，五项 blocker，详见下方原报告。
verdict: 不放行。
audit-envelope: changed=规划及两份登记测试; invariants=C1–C11; exclusions=旧根迁移、真实用户数据、共享 manifest 优化、整体 Host 性能、提交/推送/归档; probe-budget=每不变量正常/边界/拒绝最多三例; stop=核心归属无规则、锚不能证断言或启动红证无效即停。
observations: C6 已明确快照自足不保留全因果链，RequiredFacts 未见新挂点或第二 pin；恢复红证有效，但 C2 规范链接需修正。
convergence: envelope-covered=yes; prior-root-causes=open; frontier=open; observations=open。

## 原报告原文

verifier：独立只读 S5，未参与前序实现。

scope：C1–C11；归属、原子提交、消费者状态、有效事件、恢复时序、全局状态、历史定位、授权、生命周期成本及旧根拒绝。

inputs：`R=/Users/pengweiye/Documents/codes/tagent-recovery-archive`，`P=$R/openspec/changes/recovery-coverage-and-archive-costs`；已审 P 下全部 proposal/design/tasks/specs、acceptance 台账与原始红证、根 GLOSSARY，并核对相关生产源码和登记测试。

not-given：生产实现及未来测试绿证尚不存在；未访问真实运行数据，未执行测试、结构校验脚本或任何写盘。

commands(exit)：目录 `ls`=0；`git status --short && wc -l recovery-repeat.txt`=0；测试与红证 `stat`=0。

audit-envelope：changed=规划及两份登记测试；invariants=C1–C11；exclusions=旧根迁移、真实用户数据、共享 manifest 优化、整体 Host 性能、提交/推送/归档；probe-budget=每不变量正常/边界/拒绝最多三例；stop=核心归属无规则、锚不能证断言或启动红证无效即停。

frontier：
1. **C1 blocker**：启动门→最小反例为 `$P/acceptance/red/isolation-initial.txt:4-11` 仅记录 `EncodeEventBody` 未定义的 build-fail、0 passed/0 failed；根因是初始化失败，并非共享 WAL 症状；关闭条件为当前 `$R/memory/ledger/session_journal_test.go:68-102` 在基线编译运行后，因物理隔离断言失败并保存原始日志。
2. **C3 blocker**：AtomicStore 全批承诺→`TestSessionCommitIsAtomic` 仅成功提交后读取（同文件148-165），逐键成功写也能通过；根因是锚无故障注入；关闭条件为真实 `CommitFact` 在部分写/屏障处失败，独立重开验证全批可见性或不确定结局，且无后续提交带出残键。
3. **C4/C5 blocker**：交付归属及恢复副作用→A、B 共享 session，Target.AgentID 为空时，现规则同时归属二者（`$R/assembly/host_delivery_checkpoint.go:288-296`）；`$P/design.md:47` 未给出“真实地址”的确定规则，会复制切片或重复驱动；关闭条件为明确唯一归属规则，并以双 agent、空 Agent 验收单切片、恢复后至多一次发送。
4. **C3/C8/C10/C11 blocker**：全局身份与导航→`GetEvent` 只有 EventID（`$R/memory/ledger/segment_store.go:877-887`），规划导航却只有 session→文件（`$P/design.md:60`）；冷读第二会话的键只能全扫或误报缺失，同 ID 写入 A/B 也无法全局去重。且 `store:seat` 随每个事实批写入并维护全局计数/序号（`segment_store.go:642-665,682-700`），按 Batch.Owner 分文件后会分叉；关闭条件为补齐身份定位、重复冲突及 seat/count/commitSeq 的所有权与有界成本语义，并覆盖跨会话重开反例。
5. **C9 blocker**：旧根拒绝→`session_journal_test.go:108-118` 用当前 `OpenTier` 制造“旧根”；新实现落地后它制造的是新根，测试失效；关闭条件为使用冻结的基线旧布局夹具，验证具名拒绝且文件摘要不改。

observations：C6 已明确“快照自足不保留全因果链”，RequiredFacts 只是既有 snapshotter 返回扩展，未见新挂点或第二 pin。恢复红证本身有效，但 `$P/acceptance/claims.tsv:3` 的 C2 错链到历史三态，实际依据在 `changes/02-consumer-checkpoints/specs/session-checkpoint-material/spec.md:3-11`，引用仍待修正。

convergence：envelope-covered=yes；prior-root-causes=open；frontier=open；observations=open。

verdict：**不放行**。
