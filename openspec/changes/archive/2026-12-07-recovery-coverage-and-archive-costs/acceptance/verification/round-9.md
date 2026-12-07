verifier: 独立只读 S5，≠实施者，未参与实施。
scope: R 的会话 WAL 与消费者检查点规划：独立复核八条上轮观察，并在同一冻结包络内做新扫描；裁定当前规划能否进入生产实现。
inputs: 主 design/tasks/ORCHESTRATION/orchestration spec；01–04 proposal·design·tasks·closure·derived·spec；claims.tsv；red/*；round-8；根 GLOSSARY；指定测试与必要生产源码（均只读）。
not-given: 生产实现、未来测试、校验器运行、旧根迁移、真实运行数据；未运行 go test/build/openspec，未联网，未读 wechat 数据与冻结归档。

commands:
- `git status --porcelain=v1 | wc -l` exit=0（10；生产零改）
- `grep -c TestTaskSourceIndexSurvivesHalfFailure openspec/changes/recovery-coverage-and-archive-costs/acceptance/claims.tsv` exit=1（0）
- `grep -c TestSessionWALSwitchFaultsKeepLastGoodWAL openspec/changes/recovery-coverage-and-archive-costs/acceptance/claims.tsv` exit=0（1）
- `grep -n 'a fresh view exposed' memory/ledger/atomic_store_test.go` exit=0（:444）
- `grep -n 'the legacy root opened with' memory/ledger/session_journal_test.go` exit=0（:393）
- `grep -c '^\*\*' GLOSSARY.md` exit=0（11）
- `grep -rn --include='*.go' 'func TestFrameworkReadsStayInTheirRange' . | wc -l` exit=0（0）

audit-envelope: changed=本变更规划目录+根 GLOSSARY+恢复/隔离测试（git 10 项），生产零改; invariants=类型化范围先于落盘、单会话原子提交、状态切片与恢复时序、有效事件与安全 WAL 替换、恢复无外部副作用、EventID 定位与计数不分叉、跨会话义务与按 TaskID 的来源定位、查询授权不变、完整生命周期成本、旧根拒绝; exclusions=真实运行数据、旧根迁移、共享 manifest 优化、整体 Host 性能、提交/推送/归档; probe-budget=每不变量≤3 代表、同根因合并; stop=范围无法接线、锚与机制脱节、红证非行为失败、pending 锚无判别变异

frontier: 非空
- invariant=跨会话义务与按 TaskID 的来源定位；counterexample=changes/02-consumer-checkpoints/tasks.md:3、acceptance/claims.tsv:5：半失败锚只有机制与观测（第二次读取不再扫描），无判别变异句；C4 承诺命令不含 ^TestTaskSourceIndexSurvivesHalfFailure$，而 ORCHESTRATION.md:13/91 声称已并入；root=台账处置先于产物，C4 只加入 TestTaskLookupDoNotScanEverySession 一锚；close=写明可击杀变异（修复后不回写、第二次仍重扫）并把该锚加入 C4 命令

observations: 观察1 open（同上）；观察2 closed：design.md:37 列两处读面、:65 有负结果/有界/新声明失效，与 D1.4 绑定范围读面及“索引为缓存”不冲突；观察3 closed：03 tasks:4 写明基线不可达（先行无新增文件断言于 :203 先红）与 ASCII 字面断言；观察4 closed：storage-initial.txt:3/:5 与 atomic_store_test.go:444、session_journal_test.go:393 一致；观察5 disposed：02.201 括注“含既有红测，零匹配不改变其红”属实、claims.tsv:5 含 TestTaskLookup，但 01 tasks:6 同句仍把非零归于 pending 且叶命令无零匹配守卫，C14 锚缺失时既有测试转绿后命令可绿；观察6 closed：03 tasks:4 具名五步接缝注入+重开+变异“任一步失败后仍移除旧副本”，claims.tsv:8 含之；观察7 disposed：02 tasks:3 写面已列 durable_test.go、task_checkpoint_test.go（均存在），但 r13 引用的 r12 原句不在 r12（:90 仅“验证命令注明…”）；观察8 closed：04 design.md:17 为四术语，GLOSSARY 本次 diff 恰新增四个，“只定义”对全表 11 条字面仍宽；新扫描：C7 命令未含 spec 命名的 TestSessionWALSwitchFailureKeepsOldFile（log-archival/spec.md:21、03 tasks:4 有，claims.tsv:8 无）；C4/C7 命令失败现由既有红测造成（C4 的 TestTasksRestore…、C7 的 KeepsOneActiveFile），缺失名不产生动作，归因不混；两阶段与 Sync 不矛盾，负结果失效路径已写；红证读数与台账一致（0/2、0/2、0/1、0/2、0/30）；restoreSessionCheckpoints(checkpoint.go:1069)、Seat(durable.go:431)、CheckpointSession(checkpoint.go:448)、maintainAfterCutLocked/recoverAfterMaintenanceLocked(journal_kv.go:468/534) 均在，未来文件/符号已登记，无悬空引用。

convergence: envelope-covered=yes;prior-root-causes=open;frontier=open;observations=open
verdict: 不放行

closure-check:
- 观察1 open — 02 tasks.md:3 有机制/观测无判别变异；claims.tsv:5 的 C4 命令无 ^TestTaskSourceIndexSurvivesHalfFailure$，与 ORCHESTRATION.md:13/91 不符。
- 观察2 closed — design.md:37 两处读面；design.md:65 负结果/有界/失效；与 Scan 契约不冲突。
- 观察3 closed — 03 tasks.md:4 基线不可达解释+ASCII 字面断言；switch-initial.txt:3 停在 :203。
- 观察4 closed — storage-initial.txt:3/:5 对 atomic_store_test.go:444 与 session_journal_test.go:393。
- 观察5 disposed — 02.201 括注属实、TestTaskLookup 入 C4；01 tasks.md:6 同类注记仍不实且叶命令无守卫。
- 观察6 closed — 03 tasks.md:4 五点锚+接缝+重开+判别变异；claims.tsv:8 命令含之。
- 观察7 disposed — 02 tasks.md:3 写面含两测试文件；r13 引用的 r12 原句不存在。
- 观察8 closed — 04 design.md:17 四术语；根 GLOSSARY 新增恰四条；措辞仍宽。

### Critical Files for Implementation
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/acceptance/claims.tsv
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/changes/02-consumer-checkpoints/tasks.md
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/ORCHESTRATION.md
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/changes/01-session-store/tasks.md
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/changes/03-session-retention/tasks.md
