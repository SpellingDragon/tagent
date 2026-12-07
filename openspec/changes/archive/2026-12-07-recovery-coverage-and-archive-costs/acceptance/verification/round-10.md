verifier: 独立只读 S5，≠实施者，未参与实施。
scope: 对 R 的会话 WAL 与消费者检查点规划复核 F、O5、O7、O8、C7 锚，并在同一冻结包络内新扫描，判断能否进入生产实现。
inputs: 主 design、tasks、ORCHESTRATION、orchestration spec；01–04 的 proposal、design、tasks、closure、derived、spec；claims.tsv；red 目录下的日志；round-9；GLOSSARY；指定测试与必要生产源码（只读）。
not-given: 生产实现、未来测试、树外 validate.sh、旧根迁移、真实运行数据；未运行 go test/build/openspec，未联网，未读 wechat 数据与冻结归档。
commands:
- `cd openspec/changes/recovery-coverage-and-archive-costs && grep -n 'TestTaskSourceIndexSurvivesHalfFailure\|TestSessionWALSwitchFailureKeepsOldFile' acceptance/claims.tsv` exit=0（:5、:8）
- `grep -rn TestFrameworkReadsStayInTheirRange --include='*.go' . | wc -l` exit=0（0；grep 本身 exit=1）
- `grep -n 'no tests to run' scripts/gates/test_check_event_integrity_mutations.py; grep -n 'would match nothing and go test would exit 0' .github/workflows/provider-contract.yml` exit=0（:351、:558；:69）
- `grep -c '^\*\*' GLOSSARY.md` exit=0（11）
audit-envelope: changed=本变更规划目录+根 GLOSSARY+恢复/隔离测试（git 10 项，生产零改）; invariants=类型化范围先于落盘、单会话原子提交、状态切片与恢复时序、有效事件与安全 WAL 替换、恢复无外部副作用、EventID 定位与计数不分叉、跨会话义务与按 TaskID 的来源定位、查询授权不变、完整生命周期成本、旧根拒绝; exclusions=真实运行数据、旧根迁移、共享 manifest 优化、整体 Host 性能、提交/推送/归档; probe-budget=每不变量≤3 代表、同根因合并; stop=范围无法接线、锚与机制脱节、红证非行为失败、pending 锚无判别变异
frontier: 非空
- invariant=查询授权不变（C14）与待验锚可判别性；counterexample=acceptance/claims.tsv:15：C14 命令的 `^TestFrameworkReadsStayInTheirRange$` 零匹配时 go test exit 0 且发包级 pass（scripts/gates/test_check_event_integrity_mutations.py:347-353 归为 zero_match；.github/workflows/provider-contract.yml:69 明言缺测试名仍 exit 0），其 python 计包级 pass 后 exit 0，锚缺失仍绿；C4/C7 同构，当下 0/2、0/1 的红确由既有红测造成（缺失名不产生动作），但其红转绿后 pending 锚缺失同样可绿；root=守卫只数包级 pass/fail，不要求测试级动作，O5 处置把缺失锚拦截交给它；close=命令须要求每个具名锚至少一个测试级 pass，见 no tests to run 或零测试级动作即 exit 3，并同步改 01-session-store/tasks.md:6 与 ORCHESTRATION.md:92，C14 在锚落地前不得判绿。
observations: 02.201 首句仍把非零归于 pending 测试（括注已澄清，属措辞残余）；03.302 验证命令未含自叶新增的 ^TestSessionWALSwitchFaultsKeepLastGoodWAL$（仅 C7 命令含）；ORCHESTRATION.md:74 的 pending 枚举仅 C11/C13/五步，缺 C14 与 02.201 两锚；derived.tsv 只改指失效/重建符号，evidence_file 仍指 journal_kv.go；台账与红证读数一致（0/2、0/1、0/30、121959/760734，storage 的 :393/:444 相符），未发现新自相矛盾。
convergence: envelope-covered=yes;prior-root-causes=open;frontier=open;observations=open
verdict: 不放行

closure-check:
- F closed — claims.tsv:5 含 ^TestTaskSourceIndexSurvivesHalfFailure$；02 tasks:3 写明变异“修复后不回写或二次仍全扫必红”。
- O5 open — 01 tasks:6 改称“C14 缺失由承诺表命令零匹配守卫拦下”，但该守卫计包级 pass，锚缺失时命令仍 exit 0。
- O7 closed — ORCHESTRATION:91 改“记于本行”，全篇无“以本行为准”，④确列两测试文件。
- O8 disposed — 04 design:17 改“本变更相关定义只有四条”，与 GLOSSARY 新增四条一致，不再覆盖全表 11 条。
- C7锚 closed — claims.tsv:8 含 ^TestSessionWALSwitchFailureKeepsOldFile$（测试在 memory/ledger/session_journal_test.go:255）。
