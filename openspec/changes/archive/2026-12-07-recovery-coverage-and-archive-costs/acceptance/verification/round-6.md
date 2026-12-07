verifier: 独立只读 S5，≠实施者，未参与实施。
scope: 复核 P1/C11 与两条部分开放观察，并在同一包络内做一次新扫描。
inputs: 变更目录的 design/tasks/ORCHESTRATION/编排 spec、四域的 proposal·design·tasks·closure·derived·spec、claims.tsv、red/*、round-5、GLOSSARY、指定的八份测试文件、api/durable/fact_log.go、tier_facts.go、durable.go、task_checkpoint_test.go、checkpoint_real_test.go、host_delivery_checkpoint*.go、read.go、session_journal_test.go、archive_read_test.go。
not-given: 我没有运行测试、构建或校验，没有联网，没有读 wechat 数据与冻结归档，也没有读七份主 spec 全文。
commands:
- `git status --short && git log --oneline -12` exit=0（规划与 8 处测试有改动，生产代码零改）
- `grep -rln --include='*.go' '\.Put(' . | wc -l` exit=0；限定 `*_test.go` 后为 26
- `grep -rn --include='*.go' ') Put(' .` exit=0（20 条声明：3 个非测试实现、15 个测试类型/10 个文件、2 个 OriginalStore）
- `grep -rn 'func TestFrameworkReadsStayInTheirRange' .` exit=1（零命中）
- `cat acceptance/red/navigation-cost.txt; tail -3 acceptance/red/recovery-repeat.txt` exit=0（121959/760734 与 0 passed/30 failed 与台账一致）
audit-envelope: changed=规划+GLOSSARY+8 测试、生产零改; invariants=冻结十项; exclusions=真实数据、旧根迁移、共享 manifest、整体 Host 性能、提交/推送/归档; probe-budget=每个不变量≤3 个代表、同根因合并; stop=冻结四条。
frontier: 非空
- invariant=跨会话义务（按 TaskID 读的来源定位）；counterexample=openspec/changes/recovery-coverage-and-archive-costs/changes/02-consumer-checkpoints/tasks.md:3 只禁止“全库扫描猜来源且必红”，却没有给出确定来源的机制；而同一叶的 specs/session-checkpoint-material/spec.md:38 要求“历史任务按身份读取”，assembly/task_checkpoint_test.go:268 在重启后对不在切片内的 covered 任务调用 Records，runtime/state/durable.go:561 只能按 spec 前缀扫描，design.md:39 的派生导航只覆盖 EventID；root=这条禁止性规则与本叶自己列出的 α 锚冲突，而且没有替代来源；close=登记该读的来源与计费（框架范围 TaskID→来源 派生导航，或显式跨范围点读），并补一个对“遍历全部会话 WAL 猜来源”必红的扫描计数锚。
observations: 1) 03 design.md:14 仍称 C7 锚证明“无可移历史的检查点不新增文件”，与 spec:26、03 tasks:4 及 session_journal_test.go:176-202（第三次 checkpoint 恰移走被取代检查点）脱节；design.md:77“任何检查点都不新增文件”没有排除首次移出时建立历史日志；design.md:12/28 仍写“须用户确认”，与已裁定删除冲突；03.304 称改 archive_read_test.go 的读数，但该文件不在其写面，02.203/03.302 所用的两个测试也不在各自写面，而且 26 个文件的规则把将删除的 scripts/fold-cold-root/main_test.go 也算作迁移对象；C11 锚 assembly/read_test.go:55-75 恰好 4 条（每轮 4 腿），“无漏项”与同一实现的无分页结果自比，map 顺序变异约 5/6 命中而非必红；C14 测试不存在，claims 命令零匹配也 exit 0，违背 ORCHESTRATION:27；journal.log 契约、Scan 子集、恢复读闸门、派生账改指 03.302、同一正文计数与 atomic.Bool+Once 已处置。
convergence: envelope-covered=yes;prior-root-causes=closed;frontier=open;observations=open
verdict: 不放行

closure-check:
- P1 closed — 01 tasks.md:4 的规则改为 `\.Put(` 全集，实测 26 个文件，包含 delivery_headless_test.go:224 与 retired_state_hygiene_test.go:179；archive_read_test.go 已进写面，四例与“零落地”均已写明；3 个非测试实现、10 个文件中的替身与 grep 相符。
- C11 closed — 01 tasks.md:6 写明窗口、类型、分页去重及判别变异，assembly/read_test.go:76-93 与 55-75 覆盖；claims.tsv:12 保持 pending 属实（自比与 5/6 变异记入观察）。
- observation open — C7 机制描述、首移措辞、旧工具确认残留、写面缺测试文件、C14 零匹配仍开；其余已处置。
