verifier: 独立只读 S5，不是实施者，未参与实施。
scope: 复核 F（承诺命令逐锚测试级动作守卫）和第十轮的四项观察，并在同一冻结包络内新扫描 R 的会话 WAL/消费者检查点规划能否进入生产实现。
inputs: recovery-coverage-and-archive-costs 的 design/tasks/ORCHESTRATION/specs、01–04 的 proposal/design/tasks/closure/derived/spec、claims.tsv、red/*、round-10；根 GLOSSARY；指定八份测试与必要生产源码；全部只读。
not-given: 生产实现、四个未来锚测试、树外 validate.sh、真实 go test/go build/pnpm/openspec 执行、真实运行数据、旧根迁移、提交/推送/归档；未联网，未读 wechat 数据与冻结归档。
commands:
- `cd /Users/pengweiye/Documents/codes/tagent-recovery-archive && git status --short` exit=0（7 改 3 未跟踪，生产零改）
- `cd /Users/pengweiye/Documents/codes/tagent-recovery-archive && grep -rln 'func TestFrameworkReadsStayInTheirRange(t \*testing.T)' --include='*_test.go' .` exit=1（0 命中）
- `cd /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs && grep -c 'missing named anchors' acceptance/claims.tsv` exit=0（14）
- `cd /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs && grep -c 'sys.exit(0 if not missing and pairs else 3)' acceptance/claims.tsv` exit=0（14）
- `cd /Users/pengweiye/Documents/codes/tagent-recovery-archive && grep -n 'maintainAfterCutLocked\|recoverAfterMaintenanceLocked' memory/ledger/journal_kv.go` exit=0（468/534）
- `cd /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs && grep -n 'TestSessionWALSwitchFaultsKeepLastGoodWAL' changes/03-session-retention/tasks.md` exit=0（1）
audit-envelope: changed=变更规划目录及新增的根 GLOSSARY 与恢复/隔离测试（生产代码零改）; invariants=类型化范围先于落盘、单会话原子提交、状态切片与恢复时序、有效事件与安全 WAL 替换、恢复无外部副作用、EventID 定位与计数不分叉、跨会话义务与按 TaskID 的来源定位、查询授权不变、完整生命周期成本、旧根拒绝; exclusions=真实运行数据、旧根迁移、共享 manifest 优化、整体 Host 性能、提交/推送/归档; probe-budget=每不变量最多三个代表、同根因合并; stop=范围无法接线、锚与机制脱节、红证非行为失败、pending 锚无判别变异
frontier: 空
observations: 上轮四项观察均已关闭或已处置：02.201/01.103 的注记与守卫一致；03.302 的命令包含五步故障锚；台账的 pending 枚举包含 C14 与 02.201 的两个锚；03.302 的改指包含 evidence_file，当前 derived.tsv:2 的 journal_kv.go:468/534 符号可解析；GLOSSARY 新增四条并与 04 design:17 相符；台账 r15 与红证读数一致（0/2、0/1、0/30、121959/760734）；新扫描中没有发现引用不存在或已改名的测试/符号；C4 承诺命令只列了 ./runtime/state 和 ./memory/ledger，而 02.201 的写面包含 ./assembly/task_checkpoint_test.go，如果测试落在 assembly，命令会因缺锚而红（这是安全方向，不是误判为绿），叶级验证包含三个包，这属于测试落位时同批更新命令的事项（已处置）。
envelope: acceptance/verification/round-11-envelope.md
convergence: envelope-covered=yes;prior-root-causes=closed;frontier=empty;observations=disposed
verdict: 放行

closure-check:
- F closed — claims.tsv:2–15 的 14 行都带有每个具名锚的 `missing`/`sys.exit(3)` 守卫；对 C14 零匹配的模拟（只有包级 start/pass、没有 Test 字段）得到 python_rc=3 并打印 missing；.github/workflows/provider-contract.yml:69 与 scripts/gates/test_check_event_integrity_mutations.py:351 证实零匹配时 go test 会 exit 0；用 grep 在树内匹配 TestFrameworkReadsStayInTheirRange 命中 0 条；01 tasks.md:6 与 ORCHESTRATION.md:74 已同步。
- 观察1 closed — 02 tasks.md:3 的尾注改为“本验证命令不含具名锚守卫，pending 锚…由承诺表命令在 F 阶段拦下”，不再把非零归因于 pending 测试。
- 观察2 closed — 03 tasks.md:4 的验证命令包含 `^TestSessionWALSwitchFaultsKeepLastGoodWAL$`。
- 观察3 closed — ORCHESTRATION.md:74 的 pending 枚举包含 C11、C13、C14、TestTaskLookupDoesNotScanEverySession、TestTaskSourceIndexSurvivesHalfFailure 与五步故障锚。
- 观察4 closed — 03 tasks.md:4 的改指名单列入 evidence_file；01/03/04 derived.tsv:2 当前指向 memory/ledger/journal_kv.go，maintainAfterCutLocked:468 与 recoverAfterMaintenanceLocked:534 都在，当前闭环检查可以通过；实际改指与 03.302 同批执行。
- 残余 disposed — claims.tsv:5 的 C4 命令只含 ./runtime/state 和 ./memory/ledger；02 tasks.md:3 的写面包含 ./assembly/task_checkpoint_test.go，叶级验证包含 ./runtime/task、./runtime/state 和 ./assembly；测试落位在 assembly 时承诺命令会以 missing 而红，不会误判为绿，落位时同批更新命令即可。
