verifier: 独立只读 S5，≠实施者，未参与实施。
scope: R 的会话 WAL 与消费者检查点规划：F、六条观察、C1–C14 与冻结包络的独立复核，并在同一包络内做新扫描。
inputs: 主 design/tasks/ORCHESTRATION/orchestration spec、01–04 proposal·design·tasks·closure·derived·spec、claims.tsv、red/*、round-7、GLOSSARY、指定 8 份测试；必要生产源码；校验器语义只读核对。
not-given: 生产实现与未来测试、校验器运行结果、旧根迁移、真实运行数据；未运行 go test/build/openspec，未联网，未读 wechat 数据与冻结归档。
commands:
- `git status --porcelain=v1` exit=0（规划+GLOSSARY+8 测试，生产零改）
- `git log --oneline -15` exit=0（基线 a92f245b）
- `grep -rln '\.Put(' --include='*_test.go' . | wc -l` exit=0（26）
- `grep -rn --include='*.go' 'func TestFrameworkReadsStayInTheirRange' . | wc -l` exit=0（0 命中）
- `grep -rn --include='*.go' 'func TestTaskLookupDoesNotScanEverySession' . | wc -l` exit=0（0 命中）
- `grep -n '执行前须用户确认' design.md` exit=1（零命中）
- `grep -rn --include='*.go' 'func TestTaskRestoreBoundedByCheckpoint' .` exit=0（assembly/task_checkpoint_test.go:195）
- `grep -rn 'session_journal_test.go' changes/*/tasks.md` exit=0（仅 03 tasks:4）
audit-envelope: changed=规划+GLOSSARY+8测试、生产零改; invariants=类型化范围先于落盘、单会话原子提交、状态切片与恢复时序、有效事件与安全 WAL 替换、恢复无外部副作用、EventID 定位与计数不分叉、跨会话义务与按 TaskID 来源定位、查询授权不变、完整生命周期成本、旧根拒绝; exclusions=真实运行数据、旧根迁移、共享 manifest 优化、整体 Host 性能、提交/推送/归档; probe-budget=每不变量≤3 代表、同根因合并; stop=范围无法接线到真实写入方、锚与机制脱节、红证非行为失败、pending 锚无判别变异
frontier: 空
observations: 1) 两阶段在 Sync 语义下自洽：会话声明批先、框架索引批后，两批间崩溃只留缺失索引，索引批自身原子，Sync 未被当作跨范围事务；修复的触发/按打开数计费/一致才回写已写明，但两阶段与修复无专属锚，只有稳态命中锚；2) 范围跟随恢复者与 GLOSSARY:19-21、D1.4 一致，但“未知 TaskID”仍每次重扫所有会话（无负结果/上限），“修复不是默认读路径”对缺席 ID 不成立，D1.4 未列任务管理方的框架索引读面；3) C7 新断言（session_journal_test.go:205-217）在 switch-initial.txt 未被触达（停在 :203），按机制基线会红（共享 journal.log 含 `1:idx:checkpoint:{pid}:{seq}`），实现后需整个事实族离开；bytes.Contains 与键字面编码耦合；4) storage-initial.txt 的 session_journal_test.go:379 与当前 :393 差 14 行（C7 断言后未重取），行为与消息未变；5) 02.201 的 pending 命令可零匹配绿灯；6) 五步切换矩阵只有机制+变异（03 tasks:4），无具名锚；7) 26 文件规则排除 scripts/fold-cold-root/main_test.go 的写法清楚（01 tasks:4）；除 derived.tsv 的待下线符号外未发现悬空测试/符号，但台账 r12 的 02.201 注记与产物不符；8) 04 design.md:17 称根 GLOSSARY 只定义三术语，实际含框架范围。
convergence: envelope-covered=yes;prior-root-causes=closed;frontier=empty;observations=open
verdict: 不放行

closure-check:
- F closed — design.md:65/02 tasks.md:3 写明声明先提交并同步、索引独立批同步、半失败只留缺失索引、修复按打开数计费且与声明一致才回写、索引为缓存；02 tasks.md:3 明写 derived 延到本叶，02 无 derived.tsv、02 closure.tsv:2 derived 空；TaskLookup 的 20 会话读取不随会话数增长与“遍历全部会话”变异已写（证据可判性见观察）。
- 观察1（C7）disposed — session_journal_test.go:205-217 断言被取代检查点不在任何 journal.log，:176-179 注释与 03 design.md:14 的“移入历史日志不新增文件”一致。
- 观察2（用户确认）closed — `grep '执行前须用户确认'` exit=1；design.md:53 已改为“经用户裁定随 01.101 删除”。
- 观察3（派生账）disposed — 01/03/04 derived.tsv:2 仍指 journal_kv.go:452,534 的将下线符号；03 tasks.md:4 已具名 rebuildSessionNavigation 并同批改指，03 tasks.md:6 不再重复，无误登。
- 观察4（测试文件/04.401）open — 04.401 已回退非产品措辞、锚在验证段（04 tasks.md:3）；但 02 tasks.md:3 写面无 runtime/state/durable_test.go、assembly/task_checkpoint_test.go，01 tasks.md:6 写面无 session_journal_test.go 与 C14 本叶新测文件。
- 观察5（pending 命令）open — 02 tasks.md:3 未注明 pending 使命令非零；01 tasks.md:6 虽有注记，但 -run 同时匹配既有三测，缺 TestFrameworkReadsStayInTheirRange 不会使命令非零；TestTaskLookup 无 claims 行。
- 观察6（四例）closed — 01 tasks.md:4 明写“现有跨会话一例保留，其余三例未实现前不承诺存在”；archive_read_test.go:47-69 现仅一例。

### Critical Files for Implementation
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/design.md
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/changes/02-consumer-checkpoints/tasks.md
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/openspec/changes/recovery-coverage-and-archive-costs/changes/01-session-store/tasks.md
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/memory/ledger/session_journal_test.go
- /Users/pengweiye/Documents/codes/tagent-recovery-archive/runtime/state/durable.go
