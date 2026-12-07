verifier: 独立只读 S5，≠实施者，未参与实施。
scope: 复核 P1/P2/P3 与七条观察并做新扫描，裁定本规划能否进入生产实现。
inputs: 变更目录 design/tasks/ORCHESTRATION/specs/四域 proposal·design·tasks·closure·derived·spec、claims.tsv、red/*、round-4、根 GLOSSARY、指定八测试、api/durable/fact_log.go、tier_facts.go、commit.go、checkpoint.go、host.go、host_delivery*.go、run.go、runtime/state/{durable,checkpoint}.go、FactLog_example.go、migrate.go、scripts 布局。
not-given: 未运行测试/构建/校验；未读七份主 spec 与冻结归档；未访问 wechat 数据；无生产绿证。
commands:
- `git status --short && git log --oneline -12` exit=0
- `grep -rn "func .* Put(" --include="*.go" .` exit=0（非测试实现 3、替身 15 型/10 文件）
- `grep -rln '\.Put(ctx' --include='*_test.go' . | wc -l` exit=0，=24
- `grep -rn '\.Put(' --include='*_test.go' . | sed -E 's/.*\.Put\(([^,]*),.*/\1/' | sort | uniq -c` exit=0（ctx 66、context.Background 2）
- `grep -rn "delivery_headless_test\|retired_state_hygiene_test" openspec/changes/recovery-coverage-and-archive-costs/` exit=1（零命中）
- `grep -rn 'maintainAfterCutLocked\|recoverAfterMaintenanceLocked' .` exit=0
- `tail -5 acceptance/red/recovery-repeat.txt` exit=0（0 passed, 30 failed）
audit-envelope: changed=规划/GLOSSARY/8 测试，生产零改；invariants=冻结十项；exclusions=真实数据、旧根迁移、manifest 优化、整体 Host 性能、提交/推送/归档；probe-budget=每不变量≤3、同根因合并；stop=冻结四条。
frontier: 非空
- invariant=类型化范围先于落盘（P1）；counterexample=01/tasks.md:4 规则 `grep -rln "\.Put(ctx"` 只得 24，但 tests/integration/host/delivery_headless_test.go:224 与 assembly/retired_state_hygiene_test.go:179 以 Put(context.Background(),…) 调 FactLog/TierFacts，不在任何 tasks 写面；四例锚 memory/ledger/archive_read_test.go:47 亦不在写面；root=枚举规则漏非 ctx 实参、写面不全；close=按 `\.Put(`/AST 全集逐文件入写面并补四例锚文件。
- invariant=查询授权不变（C11 pending）；counterexample=claims.tsv:12 mutation“-”，01/tasks.md:6 只给 C14 判别变异；assembly/read_test.go:28 未覆盖 spec:105-109 的窗口/类型/分页/去重；root=pending 锚缺可击杀变异且窄于场景；close=01.103 写明变异并补场景锚。
observations: 1) C10 两读数独立双红（navigation-cost.txt:3-4；archive_read_test.go:227,230），私字段已登记 03.304；2) derived.tsv 仍指 maintainAfterCutLocked/recoverAfterMaintenanceLocked（journal_kv.go:452,534，03.302 下线），改指仅登记 03.304 任务行；03.302/04.402 closure entry segment_store.go GetEvent 仍不在写面；3) 四旧工具明确下线且标待用户确认（design.md:115），表述清楚；4) 非空限定已补（design.md:34）；FactLog.Scan 无范围参数，“前缀全集”（:36）与框架读面“只读一份 WAL”（:37）缺使子集合法的接口规则；C14 测试不存在；DurableCommit readTaskLocked（durable.go:560-570）先扫 spec 才知 Source，跨会话任务读未登记；5) D3.5 已对齐 D1.6（:79），C8 旧键配方已登记；6) journal.log 仅在 design.md:77 与 01 design:11，未进 log-archival spec 与 C7 锚；C7 锚（session_journal_test.go:180-217）实覆盖“被取代检查点追加”，与 03 design:14、03 tasks:4“无可移历史”不符；首移创建历史日志与 spec:26“任何 checkpoint 都不新增文件”、D1.2“空根不预建”未定；历史日志断尾/重复故障语义未写；7) 台账与红证一致（ORCHESTRATION:27），storage-initial 行号 444/379 相符。P3 残留：锚只测调用前 0 与返回后 2，放行置于 restoreUnconsumedEvents 入口亦可过；factWindowAnswer 双会话计数受“全 sent”约束，未见互相掩盖。
convergence: envelope-covered=yes; prior-root-causes=open; frontier=open; observations=open
verdict: 不放行

closure-check:
- P1 open — 三实现与十替身已入写面、四例已写进 01/tasks.md:4；但调用方规则 24≠实际 26，delivery_headless_test.go:224 与 retired_state_hygiene_test.go:179 无归属，四例锚文件不在写面。
- P2 closed — checkpoint_real_test.go:646-651 先证折叠产物存在且 folded 已离开 replayEntryKeysOfAddress，再要求其离开 WAL（:664-667）；retention-chain.txt:3 的失败是 owed 输入不在活动 WAL；规格保留“无人读取”限定。
- P3 closed — 两会话切片落地后 :134-135 断言 0，restoreUnconsumedEvents 后 :141/154 各一次、:152-159 状态 sent、:167-171 后续启动 0；规格/02 设计/任务行同指重放返回；registerDeliverySlice 末尾放行被 150ms 击杀；入口放行残留（观察）。
- 观察 open — 第 2、6 条仍部分开放；1/3/5/7 已处置。
