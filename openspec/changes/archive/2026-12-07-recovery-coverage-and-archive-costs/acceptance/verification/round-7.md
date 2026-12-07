verifier: 独立只读 S5，≠实施者，未参与实施。
scope: 复核上一轮 F（按 TaskID 读的来源机制）与七条观察，并在同一包络内做新扫描。
inputs: 主 design/tasks/ORCHESTRATION/orchestration spec、四域 proposal·design·tasks·closure·derived·spec、claims.tsv、red/*、round-6、GLOSSARY、指定测试、durable.go、journal_kv.go、fact_log.go。
not-given: 未运行测试/构建/openspec/pnpm，未联网，未读 wechat 数据与冻结归档；生产代码未改。
commands:
- `git status --porcelain=v1; git log --oneline -12` exit=0（规划+8 测试改动，生产零改）
- `git diff --stat` exit=0（7 文件 +1097/−1）
- `grep -rln '\.Put(' --include='*_test.go' . | wc -l` exit=0（26）
- `grep -rn --include='*.go' '^func TestFrameworkReadsStayInTheirRange' .` exit=1（零命中）
- `grep -rn --include='*.go' '^func TestTaskLookupDoesNotScanEverySession' .` exit=1（零命中）
- `grep -n '执行前须用户确认' openspec/changes/recovery-coverage-and-archive-costs/design.md` exit=0
- `bash -lc 'true | python3 -c "import sys; sys.exit(3)"; rcs=(${PIPESTATUS[@]}); rc=${rcs[0]}; [ "$rc" -eq 0 ] && rc=${rcs[1]}; exit "$rc"'` exit=3（零匹配守卫模拟）
audit-envelope: changed=规划+GLOSSARY+8测试、生产零改; invariants=冻结十项（类型化范围先于落盘、单会话原子提交、状态切片与恢复时序、有效事件与安全 WAL 替换、恢复无外部副作用、EventID 定位与计数、跨会话义务与按 TaskID 来源、查询授权、完整生命周期成本、旧根拒绝）; exclusions=真实数据、旧根迁移、共享 manifest 优化、整体 Host 性能、提交/推送/归档; probe-budget=每不变量≤3 代表、同根因合并; stop=冻结四条。
frontier: 非空
- invariant=跨会话义务与按 TaskID 的来源定位；counterexample=changes/02-consumer-checkpoints/acceptance/derived.tsv:2 把 taskSourceIndex 的重建指到 readTaskLocked，但 runtime/state/durable.go:560-565 只按 specPrefix+taskID 扫本 log 的 spec、不产出 Source，durable.go:431 的 Seat 不读写索引；design.md:65 的“从来源声明重建”在索引缺失时须先知 Source，唯一路径是遍历全部会话 WAL，即 02 tasks.md:3 禁止的变异；design.md:37 一单一范围使框架索引（:50）与来源声明（:36）只能两批，次序与半失败未写；root=重建/失效入口与机制脱节，修复与禁令同构，索引与权威的原子边界未定；close=写明声明先 Sync、索引后批及半失败处置，命名重建入口与键族，并给 pending 锚规定会话 WAL 打开计数或具名修复报告的可观测断言与变异。
observations: C7 措辞部分关闭（design.md:78、log-archival/spec.md:26 已补首移例外；session_journal_test.go:176,202 仍写 nothing left to move，且未断言被取代检查点已移出）；design.md:53 仍写“执行前须用户确认”，与 :116/01 tasks.md:4 矛盾；派生账 01/03/04 derived.tsv:2 仍指 journal_kv.go:468,534 的待下线符号，03.302 与 03.304 都声称改指且未命名新符号；assembly/checkpoint_real_test.go 的 5 个锚不在任何叶写面，02.202/04.401 的锚落在 02.203 的 host_delivery_checkpoint_test.go；01.103/02.201 的验证命令无零匹配守卫却含不存在的两测，claims C4 不跑 TaskLookup，零匹配可绿灯；TestBatchRejectsCrossSessionOwner 只覆盖跨会话一例，未覆盖 01 tasks.md:4 的 nil/缺 agent/缺 session，也未断言零落地；C11 锚以夹具自身 8 条（2 轮×4 腿）为外部真值，同页两次与窗口/类型断言与 checkpoint_test.go:1370-1388 一致，Limit 5 分页 5+3、非自比；C14 守卫实测 exit=3，C7/C10 红证行号与当前测试一致。
convergence: envelope-covered=yes;prior-root-causes=closed;frontier=open;observations=open
verdict: 不放行

closure-check:
- F open — derived.tsv:2 的 readTaskLocked（durable.go:560-565）不能从来源声明重建索引，修复只能扫全会话，与 02 tasks.md:3 的变异同构。
- 观察1（C7 无可移历史）disposed — 03 design.md:14 已改为“被取代检查点移入历史日志不新增文件”，残留注释见 observations。
- 观察2（首移创建未排除）disposed — design.md:78 与 log-archival/spec.md:26 已补“首次移出创建该历史日志”。
- 观察3（用户确认）open — design.md:53 仍写“执行前须用户确认”。
- 观察4（测试文件/26 规则）closed — 03 tasks.md:6、02 tasks.md:5、03 tasks.md:4 已入写面；01 tasks.md:4 的 26 文件规则排除将删除的 fold-cold-root/main_test.go。
- 观察5（C11）closed — read_test.go:53-107 以夹具键序为期望、分页无重叠无漏项、窗口/类型断言相符；map 顺序变异近必红。
- 观察6（C14 不存在+零匹配 exit0）closed — 守卫实测 exit=3；测试不存在属 pending，变异在 01 tasks.md:6。
- 观察7（台账红证）closed — red 行号与当前测试相符，0/30 与 121959/760734 可复读。

### Critical Files for Implementation
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/design.md
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/changes/02-consumer-checkpoints/tasks.md
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/changes/02-consumer-checkpoints/acceptance/derived.tsv
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/runtime/state/durable.go
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/memory/ledger/session_journal_test.go
