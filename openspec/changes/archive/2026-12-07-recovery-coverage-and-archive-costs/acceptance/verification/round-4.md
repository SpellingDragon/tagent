verifier: 独立只读 S5，≠实施者，未参与实施。
scope: 裁定 recovery-coverage-and-archive-costs 会话 WAL 与消费者检查点规划能否进入生产实现。
inputs: 变更目录全部产物（design/tasks/ORCHESTRATION/四域 proposal·design·tasks·closure·derived·spec、claims、red/*、round-3）、根 GLOSSARY、指定八份测试、清单所列生产源、examples/contract/api_durable/FactLog_example.go。
not-given: 未运行任何测试或校验脚本；C10 第二读数与 SwitchFailure 无基线读数；未读主 spec 七份与冻结归档。
commands:
- git status --short && git log --oneline -20 → exit=0
- git diff --name-only a92f245b..HEAD → 空（生产零改），exit=0
- grep -rnE '\) Put\(' 全库 → exit=0，FactLog 实现 19 处
- grep -rnE '(Batch|Fetch)\{' 非测试 → exit=0，构造点全在登记文件内
- grep -rnE 'RequiredFacts' 全库 → exit=0，仅两处测试名

audit-envelope: changed=规划/GLOSSARY/8 测试，生产零改； invariants=同冻结十项； exclusions=同冻结五项； probe-budget=每不变量≤3、同根因合并； stop=同冻结四条
frontier: 非空
- invariant=类型化范围先于落盘；counterexample=examples/contract/api_durable/FactLog_example.go:19,53 是根模块非测试 FactLog 实现，另有 10 个 _test.go 替身（host_delivery_test.go:1149、event_integrity_test.go:638,2933 等），均不在 01/tasks.md:4 写面，Put 改签名即 go build/vet 断；archive_read_test.go:47-65 裸批无 Owner，可仅凭 nil 拒绝转绿，“不完整地址同样拒绝”无例；root=F1 写面仍不全、α⁻ 锚不分叉；orchestration/spec.md:20 禁代理扩白名单； close=逐文件列入写面，补带合法 Owner 的跨会话批与缺 agent、缺 session 两例
- invariant=有效事件与安全 WAL 替换；counterexample=checkpoint_real_test.go:661-666 要求 unfinished-0-0、folded-1-3 离开活动 WAL，但二者是投影在册条目（checkpoint.go:1432），启动时 restoreSurvivors 逐条按身份读（run.go:3101-3110），design.md:63,74 定投影幸存者为有效事件；root=C6 锚负半与规格的保留定义相反，按设计实现必红； close=夹具先真实折叠使原腿离开呈现，或改写 D2/D3.2 与 restoreSurvivors 读路径
- invariant=恢复无外部副作用；counterexample=host_delivery_checkpoint_test.go:158-172 的完成点是单次 RestoreState 返回，生产启动按会话逐次调用（checkpoint.go:1073-1077,1112）；root=“每调用末尾放行”可过锚，却在后一会话仍恢复时发送，窄于规格“同一恢复中更晚的切片”； close=门控钉到启动序列恢复完成点，并加双会话变体

observations: 1. C10 第二读数无红证（navigation-cost.txt 止于 archive_read_test.go:226），且读旧定位器私有字段（:207-216），未入 03.304“三个改到会话历史读面”登记；small(2,2) 与 large(12,200) 同改历史与在飞。；2. 三份 derived.tsv 把 sessionNavigation 的失效/重建指到 sealSegment/rebuildSegmentIndex（journal_segment.go:508,761，03.302 待下线）；03.302、04.402 闭环入口 segment_store.go GetEvent 不在其写面。；3. migrate.go 实为读旧分片快照、向新目标写裸批（:76,95-100），“同一开点拒绝”不适用；scripts/migrate-kv 未列，其测试去向未定。；4. design.md:34“nil 一律拒绝”与登记表“空批不需要范围”缺非空限定；FactLog.Scan/Get 无范围参数，D1.4“全局折叠只读一份 WAL”在读侧无机制。；5. design.md:77 D3.5“只保存会话→文件”与 D1.6 相反；C8 损伤配方写死 1:idx:/1:meta: 旧键且 nil 范围裸批。；6. 多锚以 journal.log 认会话 WAL（checkpoint_real_test.go:602），框架 WAL 同名则假红；C7 锚未建立“无可移历史”前提（被取代的 checkpoint 是否移出未定）。；7. ORCHESTRATION.md:27 引 121,955/774,499，红证为 121,940/774,397；storage-initial.txt 行号 :126≠现 ：378，凭据未重取。

convergence: envelope-covered=yes;prior-root-causes=open;frontier=open;observations=open
verdict: 不放行

closure-check:
- F1 open — 三处框架调用方、落点标记、migrate 与两 scripts 已入表（design.md:45-52），Scope 零值规则自洽；但非测试实现与替身文件仍未入写面，“一次编译通过”不成立。
- F2 open — C6 红因已是保留机制（retention-chain.txt:3），C7 经真实 CommitFact，C10 有 A/B 与文件字节；但 C6 负半与幸存者规则相反。
- F3 closed — 三子场景各建 run、候选集显式（:212-328），经 CommitToSession 与 CheckpointSession；门控 0/1/0 走真实 RestoreState（:158-203）并验终值；受理处三处一致（design.md:64、02 design:22、02 tasks:5）。
- F4 closed — 导航规则 D1.6、03 规格：33-45、03.304 一致且无相反表述；三种损伤在 segment_store.go:537-540,552-554 答 held=false err=nil；C13 如实 pending 并写明变异（02 tasks:6），[C13] 与登记表闭合。
