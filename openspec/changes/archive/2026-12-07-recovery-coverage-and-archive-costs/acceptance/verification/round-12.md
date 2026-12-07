verifier: 独立只读验证者（F 阶段 round-12），不是实施者，未参与实施；只读审计，除本报告外未改仓库任何文件，未提交、未推送、未联网。
scope: 复核冻结包络 a 至 j 十条不变量在当前树上的承载锚与机制；复跑 15 条叶命令与 03.305 的两条短锚，在隔离副本上抽查 claims 变异击杀并做否定探针；核对 changed 所列项与树一致；包络外发现入 observations，阻断项入 frontier。
inputs: ORCHESTRATION.md（r1 至 r83）、四域 tasks 与 design 与 spec、design.md、claims.tsv、ledger.tsv、round-12-envelope.md、/tmp/claims-f2.log、/tmp/f2-tests.log、/tmp/f2-serial.log；生产源码 memory/ledger、assembly、runtime/state、api/durable、api/event；全部只读。验证时的树指纹：HEAD a92f245bcd54bfd3bde178f83da9964857217747，暂存 diff 的 sha256 为 2676fdbdd062c7fd42256896f6423cb148c4f5ab85aa445fc455819104c633dd，未暂存 diff 的 sha256 为 44046cecdb1dcf7f25e45ddf1bc3b5160d42ae9a90f14d9b17d65333f2d585ca（只含 ORCHESTRATION.md 的 r83 与重制的 C10.patch），未跟踪文件只有 round-12-envelope.md。
not-given: 真实运行数据、旧根迁移、整体 Host 性能、提交、推送、归档。未独立复跑的部分：bash scripts/lint.sh 全门（引编排者凭据 rc=0，本审只跑 gofmt 与三包 go vet）；claims f 全量（会向工作树应用变异补丁，本审只在 /tmp 隔离副本抽查 C9 与 C10）；validate.sh review 与 leaf guard（leaf guard 发现台账树哈希过期时会在当前树重跑并追加 ledger.tsv，属写操作）；TestSymptomAnchorPerGenerationCostFlatOverALongRun（编排者的串行全量正在 assembly 包上运行，避免争用，引台账 2026-12-07T20:56:56 行）。
envelope: acceptance/verification/round-12-envelope.md sha256=ea702ce7d7cd66de2de8b9a1586797250779de4201cfc3b1e4a79bc933c6a98c
- a：TestBatchRejectsCrossSessionOwner PASS（exit=0）；同族 TestTierFactsUsesTaskSourceSession、TestSessionWALRejectsOtherSessionFact、TestFrameworkWritesStayOutOfSessionWALs、TestFrameworkReadsStayInTheirRange PASS（exit=0）
- b：TestSessionCommitFailureIsAtomic PASS（exit=0）；同族 TestBatchDeletesNameTheirRange PASS（exit=0）
- c：TestSessionRecoveryKeepsUncheckpointedSibling PASS（exit=0）；同族 TestSessionMaterialNamesRequiredFacts、TestSessionCheckpointWithoutRequiredStateIsRefused、TestSessionCheckpointKeysCarryContentIdentity、TestSiblingSessionsOfOneAgentFileDistinctCheckpoints、TestSessionRecoveryDoesNotNeedFrameworkCheckpoint PASS（exit=0）
- d：正锚 TestSessionWALSwitchKeepsOneActiveFile、TestSessionWALSwitchFailureKeepsOldFile、TestSessionWALSwitchFaultsKeepLastGoodWAL、TestSessionWALConsumersRemainConnected、TestSessionRetentionKeepsRequiredFacts、TestTaskCheckpointDoesNotPinWholeHistory PASS（exit=0）；否定探针 FAIL，历史确认步骤部分写入后，重试路径丢失已提交事实，见 frontier
- e：TestRecoveryCompletesBeforeDeliveryRetries PASS（exit=0）；同族 TestReplayFiresNoSettleDuringRebuild、TestRecoveryResumesInterruptedRetry PASS（exit=0）
- f：TestSessionIdentityRead、TestSessionNavigationDamageIsNotAbsence、TestSessionHistoryReadPreservesFacts、TestSessionHistoryMissingAndCorruptAreDistinct PASS（exit=0）；同一否定探针显示重开后丢失的事实被答成 held=false 且 err=nil，见 frontier
- g：TestTasksRestoreFromTheirSourceSession PASS（exit=0）；同族 TestTaskLookupDoesNotScanEverySession、TestTaskSourceIndexSurvivesHalfFailure、TestTaskRestoreBoundedByCheckpoint、TestUnscopedDeliveryUsesOneOwner、TestDeliveryPendingPredicate、TestUnsettledDeliverySurvivesRestart PASS（exit=0）
- h：TestSessionQueryPreservesAuthorization PASS（exit=0）；同族 TestFrameworkReadsStayInTheirRange PASS（exit=0）
- i：TestSessionWALCostFollowsActiveWork PASS（exit=0）；同族 TestSessionNavigationResidentIsBounded、TestQuiesceUnsettledSingleSource PASS（exit=0）；TestSoakContinuity 首跑 exit=1（负载型启动窗超限）后两次 PASS（exit=0）；TestSymptomAnchorPerGenerationCostFlatOverALongRun 未复跑
- j：TestSessionWALRejectsLegacyRoot PASS（exit=0）；C9 变异在隔离副本被击杀（exit=1）
commands:
- `go test ./memory/ledger -run '^(TestSessionEventsLandInSeparateWALFiles|TestSessionWALRejectsLegacyRoot)$' -count=1 -v`（叶 00.100）exit=0
- `go test ./memory/ledger -run '^(TestBatchRejectsCrossSessionOwner|TestTierFactsUsesTaskSourceSession|TestSessionWALRejectsOtherSessionFact)$' -count=1 -v`（叶 01.101）exit=0
- `go test ./memory/ledger ./assembly -run '^(TestSessionEventsLandInSeparateWALFiles|TestSessionWALRejectsOtherSessionFact|TestSessionWALRejectsLegacyRoot|TestSessionCommitFailureIsAtomic|TestBatchDeletesNameTheirRange|TestFrameworkWritesStayOutOfSessionWALs)$' -count=1 -v`（叶 01.102）exit=0
- `go test ./memory/ledger ./assembly -run '^(TestFrameworkReadsStayInTheirRange|TestSessionQueryPreservesAuthorization|TestSessionIdentityRead|TestBatchRejectsCrossSessionOwner)$' -count=1 -v`（叶 01.103）exit=0
- `go test ./runtime/state ./assembly -run '^(TestTasksRestoreFromTheirSourceSession|TestTaskRestoreBoundedByCheckpoint|TestTaskLookupDoesNotScanEverySession|TestTaskSourceIndexSurvivesHalfFailure)$' -count=1 -v`（叶 02.201）exit=0
- `go test ./assembly -run '^(TestSessionMaterialNamesRequiredFacts|TestRecoveryKeepsUnansweredInput|TestSessionCheckpointWithoutRequiredStateIsRefused)$' -count=1 -v`（叶 02.202）exit=0
- `go test ./assembly -run '^(TestRecoveryCompletesBeforeDeliveryRetries|TestUnscopedDeliveryUsesOneOwner|TestRecoveryResumesInterruptedRetry|TestReplayFiresNoSettleDuringRebuild)$' -count=1 -v`（叶 02.203）exit=0
- `go test ./memory/ledger ./assembly -run '^(TestSessionCheckpointKeysCarryContentIdentity|TestSiblingSessionsOfOneAgentFileDistinctCheckpoints|TestSessionWALRejectsLegacyRoot)$' -count=1 -v`（叶 02.204）exit=0
- `go test ./assembly -run '^(TestSessionRetentionKeepsRequiredFacts|TestTaskCheckpointDoesNotPinWholeHistory|TestDeliveryPendingPredicate|TestUnsettledDeliverySurvivesRestart)$' -count=1 -v`（叶 03.301，67 秒）exit=0
- `go test ./memory/ledger ./assembly -run '^(TestSessionWALSwitchKeepsOneActiveFile|TestSessionWALSwitchFailureKeepsOldFile|TestSessionWALSwitchFaultsKeepLastGoodWAL|TestSessionWALConsumersRemainConnected)$' -count=1 -v`（叶 03.302）exit=0
- `go test ./assembly -run '^(TestSessionRecoveryDoesNotNeedFrameworkCheckpoint|TestSessionRecoveryKeepsUncheckpointedSibling|TestSessionCheckpointWithoutRequiredStateIsRefused)$' -count=1 -v`（叶 03.303）exit=0
- `go test ./memory/ledger -run '^(TestSessionHistoryReadPreservesFacts|TestSessionNavigationDamageIsNotAbsence|TestSessionHistoryMissingAndCorruptAreDistinct|TestSessionNavigationResidentIsBounded)$' -count=1 -v`（叶 03.304）exit=0
- `go test ./tests/integration/host -run '^(TestQuiesceUnsettledSingleSource|TestSoakContinuity)$' -count=1 -v`（叶 03.305 的两条短锚，首跑）exit=1，红因为 TestSoakContinuity 的 leak child 报 `invoke inv-s8-e1: context deadline exceeded`
- `go test ./tests/integration/host -run '^TestSoakContinuity$' -count=2 -v`（同机复跑两次）exit=0，`--- PASS: TestSoakContinuity (154.31s)` 与 `--- PASS: TestSoakContinuity (88.62s)`
- `git archive a92f245b` 解出到 /tmp/r12-base 后 `go test ./tests/integration/host -run '^TestSoakContinuity$' -count=1 -v`（基线对照）exit=0，resident evidence elapsed=21568ms；当前树三次读数为 24000、22342、21639ms
- `go test ./assembly -run '^(TestSessionRecoveryKeepsUncheckpointedSibling|TestSessionWALConsumersRemainConnected|TestSessionCheckpointWithoutRequiredStateIsRefused)$' -count=1 -v`（叶 04.401）exit=0
- `go test ./memory/ledger -run '^(TestSessionWALCostFollowsActiveWork|TestSessionWALSwitchFailureKeepsOldFile|TestSessionNavigationResidentIsBounded)$' -count=1 -v`（叶 04.402）exit=0
- `go test ./memory/ledger -run '^(TestSessionWALRejectsLegacyRoot|TestSessionNavigationDamageIsNotAbsence)$' -count=1 -v`（叶 04.403）exit=0
- 仓库的 rsync 副本 /tmp/r12-copy（Go 源与树 diff 为空）上应用 C10.patch 后 `go test ./memory/ledger -run '^TestSessionWALCostFollowsActiveWork$' -count=1 -json -timeout=120s` exit=1，测试级 fail 一条；反向应用后目标文件字节一致
- 同一副本上应用 C9.patch 后 `go test ./memory/ledger -run '^TestSessionWALRejectsLegacyRoot$' -count=1 -json -timeout=120s` exit=1，测试级 fail 一条；反向应用后目标文件字节一致
- 同一副本上放入记录型探针后 `go test -vet=off ./memory/ledger -run '^TestR12' -count=10 -v` exit=0，探针只记录不断言，两种注入 10 次同局，对照 10 次全程可读
- 同一副本上 `go test -vet=off ./assembly -run '^TestR12AnchoredTail' -count=5 -v` exit=0，filer 停止时 5 次均为 anchored decoded=91 full decoded=91
- `gofmt -l . examples/wechat-bot examples/cli-host` exit=0，输出为空
- `go vet ./memory/ledger ./runtime/state ./tests/integration/host` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh leaf status openspec/changes/recovery-coverage-and-archive-costs` exit=0，四域 4/4、4/4、5/5、3/3，ledger.tsv 行数不变
- `grep -rnE 'sealSegment|archiveManifest|convergeArchiveStructure|hot_shrink|ArchiveRoot|pinnedFacts|deliveryPins' --include='*.go' .` exit=1，零命中
- `grep -rnE 'pinFact|unpinFact|keepPinnedLocked|journal_segment|ResolveArchiveRoot|ErrArchiveConfig|openJournalViewWithArchive|checkpointCutOfKey' --include='*.go' .` exit=1，零命中
- `grep -rlE 'sealSegment|archiveManifest|convergeArchiveStructure|hot_shrink|ArchiveRoot|pinnedFacts|deliveryPins' --exclude-dir=openspec --exclude-dir=.git --exclude-dir=examples .` exit=0，只列出 CHANGELOG.md
- `ls memory/ledger/archive.go memory/ledger/hot_shrink.go memory/ledger/journal_segment.go memory/ledger/migrate.go scripts/fold-cold-root scripts/migrate-kv scripts/recover-kv` exit=1，七个路径均 No such file or directory
frontier: 一项 blocker，落在不变量 d 与 f。会话 WAL 切换在历史确认步骤发生部分写入之后，同一会话后续 checkpoint 的重试把移出记录追加在断帧之后并完成 rename。运行期该会话的全部历史读答 ErrArchiveCorrupt；下一次带写权限的重开把 history.log 截到最后完整帧，本例为 0 字节，已提交事实永久丢失并被答成 held=false、err=nil。既有五步故障矩阵只在每一步运行之前注入停止，没有覆盖这一结局，详见第三节。
observations: 八条包络外观察，均已写明处置去向。O1 至 O3 是既有的时限型与竞态型红，结构自基线未变；O4 至 O7 是提交前应改的注释、测试残留与文档；O8 是缓存与句柄的残余风险说明。
convergence: envelope-covered=yes;prior-root-causes=closed;frontier=nonempty;observations=open
verdict: 不放行

# Round-12 独立验证报告（F 阶段终审）

## 一、结论

verdict 不放行。15 条叶命令在当前树上全部 exit=0 且具名锚在测试级 PASS；03.305 的 TestQuiesceUnsettledSingleSource PASS，TestSoakContinuity 首跑红、复跑两次 PASS；claims 的 14 个变异编排者已全数击杀，本审在隔离副本独立击杀 C9 与 C10。否定探针在不变量 d 上给出行为失败，并连带破坏 f 的三态，构成一项 blocker。其余八条观察不构成阻断，其中四条应在提交前改掉。

## 二、逐不变量核对

| 不变量 | 复跑的代表锚 | 机制读证 | claims |
|---|---|---|---|
| a 类型化范围先于落盘 | TestBatchRejectsCrossSessionOwner、TestSessionWALRejectsOtherSessionFact、TestFrameworkWritesStayOutOfSessionWALs、TestFrameworkReadsStayInTheirRange | api/durable/fact_log.go:40 的 Scope 只有会话与框架两个取值，零值答 ErrScopeMissing、不完整地址答 ErrScopeIncomplete；memory/ledger/session_journal.go:99 的 rangeKeyOfBatch 在开任何 range 之前拒绝携带数据而无范围的批；memory/ledger/tier_facts.go:42 的绑定读面 | C1、C14 绿 |
| b 单会话原子提交 | TestSessionCommitFailureIsAtomic、TestBatchDeletesNameTheirRange | 一帧一批，屏障失败答 ErrCommitUncertain 且不发布；无席 range 不答事件族（session_journal.go:422） | C3 绿 |
| c 状态切片与恢复时序 | TestSessionRecoveryKeepsUncheckpointedSibling、TestSessionCheckpointKeysCarryContentIdentity、TestSessionCheckpointWithoutRequiredStateIsRefused | assembly/checkpoint.go:1211 的 noteSessionCheckpointCut 按 partition 加 session 逐链记切点；会话 checkpoint 的键取内容身份 | C2、C13 绿 |
| d 有效事件与安全 WAL 替换 | 六条正锚 PASS；否定探针 FAIL | session_journal.go:1125 的保留集、1506 的切换；重试路径在 journal_kv.go:344 自述为由同会话后续 checkpoint 重试 | C6、C7 绿，但矩阵未覆盖步骤内的部分写入 |
| e 恢复无外部副作用 | TestRecoveryCompletesBeforeDeliveryRetries、TestReplayFiresNoSettleDuringRebuild | assembly/host_delivery_checkpoint.go:330 的 restoreDeliverySlice 只登记义务，驱动在完成点之后 | C5 绿 |
| f EventID 定位与计数不分叉 | TestSessionIdentityRead、TestSessionNavigationDamageIsNotAbsence、TestSessionHistoryMissingAndCorruptAreDistinct | memory/ledger/session_navigation.go 的三态与按帧重建；否探针重开后答成不存在 | C8 绿 |
| g 跨会话义务与按 TaskID 的来源定位 | TestTasksRestoreFromTheirSourceSession、TestTaskLookupDoesNotScanEverySession、TestTaskSourceIndexSurvivesHalfFailure、TestUnscopedDeliveryUsesOneOwner | runtime/state/durable.go 的来源索引与具名修复；assembly/host_delivery.go:2145 的空 Agent 归一化 | C4、C12 绿 |
| h 查询授权不变 | TestSessionQueryPreservesAuthorization、TestFrameworkReadsStayInTheirRange | assembly/read.go:138 的 queryPartitionsOf | C11 绿 |
| i 完整生命周期成本 | TestSessionWALCostFollowsActiveWork、TestSessionNavigationResidentIsBounded、TestQuiesceUnsettledSingleSource；TestSoakContinuity 二比一 | 每会话 range 各持 history.log；长跑锚未复跑 | C10 绿，本审独立击杀 |
| j 旧根拒绝 | TestSessionWALRejectsLegacyRoot | session_journal.go:138 拒绝持有 kv 目录的根；config.go:149 拒绝分片与封段布局；journal_test.go:421 仍钉后者 | C9 绿，本审独立击杀 |

## 三、Frontier：历史确认部分写入后的重试丢失已提交事实

### 触发序列

1. 会话提交事实 old-a 与首个 checkpoint，切换在历史确认步骤只写入记录的一部分即失败。现实中卷写满或超限时 os.File.Write 返回短写与错误，磁盘上留下同一形态。
2. 该次切换答 ErrCommitUncertain，活动 WAL 未被改动，读仍然成立。
3. 同一进程内该会话的后续 checkpoint 触发切换。journal_kv.go:344 写明这是设计的重试路径。
4. identities 在 session_journal.go:1322 重新读文件，readHistoryFrames 把尾部断帧当作未完成而不报损坏，于是确认集不含它；切换把全部移出记录追加在断帧之后，随后写临时 WAL、同步、rename、目录同步全部成功。
5. 此后该会话的任何历史读在 readHistoryFrames 遇到断帧：首帧头声明了整帧长度，后面的追加字节凑够了长度，校验不符，答 ErrArchiveCorrupt。
6. 下一次带写权限的重开在 openSessionHistory 把文件截到 walk.complete，本例为 0；被移出且已从活动 WAL 删除的事实消失，读取答 held=false、err=nil。

### 复现与证据

两个探针在 /tmp/r12-copy 上各运行 10 次，结局相同。探针只记录不断言，源文件在 /tmp/r12/probe，不在仓库内。

- 接缝注入。以包内测试桥接把切换接缝的 appendHistory 置为“写入前半份并同步后返回错误”，一次生效，之后的确认走真实追加。
- 内核真实短写。同一接缝位置只在真实追加前后设置与恢复 RLIMIT_FSIZE=600，追加本身由内核执行。

内核短写探针的记录原文，临时根目录已缩写：

- 步骤 1：`outcome=3 err=… the checkpoint of …/session-a is on disk, but its superseded records were not confirmed in …/history.log: … write …/history.log: file too large history=6`，失败切换后 old-a 与首个 checkpoint 均 `held=true err=nil`。
- 步骤 2：`later checkpoint of the same session: outcome=0 err=nil history=3136 bytes`。
- 重试后进程内读取：old-a 与首个 checkpoint 均 `held=false err=memory: the stated record is not readable as one statement: the history log … states the checksum 2855290822 of the frame at the byte 0 beside the 3190267132 its bytes carry`。
- 重开：notice 为 `the history log … ends in a frame its writer did not finish at the byte 0: 3136 byte(s) past the last complete frame are cut`，磁盘上 history.log 为 0 字节，old-a 与首个 checkpoint 均 `held=false err=nil`。
- 对照。以 SetSessionWALSwitchFault 设 history 步骤、即写前即停，再走同一序列：history 为 2536 字节，重试后与重开后三个事实全部 `held=true err=nil`。

### 违反的条款

- log-archival 的“历史确认后原子替换单会话 WAL”：离开活动 WAL 的历史原文 SHALL 先可靠进入历史读面，再发布新 WAL；任一失败 SHALL 保留最后良好副本并允许重试。重试在历史日志损坏的情况下完成了 rename。
- “定位读三态不折叠”：重开后丢失的事实被答成从未陈述。
- “派生态按开放项计量且历史事实不销毁”：活动 WAL 收缩后历史原文不再可查。
- D3 第 3 条“先可靠落盘，再发布本会话新 WAL”。

### 处置方向

- 修法二选一。其一，带写权限的视图在追加历史之前先把断尾截回最后完整帧并按截后字节重建确认集，遇校验不符的整帧答 ErrArchiveCorrupt 并拒绝切换。其二，追加失败时把文件截回追加前的大小并使确认集失效。两者都要让 identities 对断尾与损坏帧给出与 openSessionHistory 相同的处置。
- 判别锚。五步故障矩阵的 history 步骤补一条步骤内故障：写入部分记录并同步后报错，随后同会话再提交一个 checkpoint；断言被取代的事实在进程内、只读视图与重开后均可按身份读取。变异为去掉上述修复，该锚必红。
- 锚定后 C7 的承诺命令应包含该锚，03.302 的叶行补写面与说明。

## 四、Observations

- O1 负载型红之一，TestUnsettledDeliverySurvivesRestart。/tmp/f2-tests.log 的红因为 `commit filler 1835: context deadline exceeded`，120.17 秒。测试体与基线逐字相同：120 秒 ctx 下逐条提交 2080 个事实，成本由 fsync 延迟决定。本审定向复跑 63.61 秒 PASS。处置：既有预算型脆弱，非本变更回归；另立清理项，以批量种子或慢测拆分处理，不加超时。
- O2 负载型红之二，TestAnchoredRebuildReplaysTheTail。断言 anchored 的 Decoded 小于 full 的 Decoded，只因后台 checkpoint filer 在全量走查之前落入的会话 checkpoint 事实而成立：锚走查跳过 checkpoint 事实，全量走查解码它们。filer 在首次提交前停止时 5 次均为 anchored decoded=91、full decoded=91，与 /tmp/f2-tests.log 的红一致；filer 在走查前 join 时 full 为 101 到 117。测试体与 run.go:3115 的 seedAnchorSurvivors 逻辑自基线未变。处置：既有测试竞态，另立；在走查前调用 stopCheckpointFiler，或把断言改成确定量。
- O3 Soak 首跑红。leak child 的 120 秒启动窗被 40 次调用耗尽，`invoke inv-s8-e1: context deadline exceeded`。同机复跑两次 PASS，预算证据两次均为 baseline 11 fds、last 11 fds。基线对照的 resident evidence 为 21568ms，当前树为 24000、22342、21639ms，每次调用的成本持平。处置：既有预算型，非本变更回归。CI 主矩阵以 `-p 4 -short` 运行，Soak 在 -short 下跳过，O1 与 O2 两条用例在 -p 4 下仍可能红。
- O4 注释与代码矛盾，四处。携带数据而无范围的批已被 session_journal.go:103 以 ErrScopeMissing 拒绝并有 TestBatchDeletesNameTheirRange 钉住，下列注释仍称这种批落入根自有日志：session_journal.go:6 至 7、93 至 96、495 至 497，config.go:45 至 46。处置：提交前改为只有不携带数据的屏障批落入根自有日志。
- O5 测试侧旧机器残留。assembly/checkpoint_test.go 约 5827 至 6367 行的 runHotLogPlateau、hotLogLogSamples、hotLogPercentile、hotLogManifestOf、hotLogArchiveArtifacts、hotLogPhysicalBytes、hotLogDirectoryBytes 没有任何用例调用，其中含 manifest.a 与 manifest.b 的读取和封段头的解析。changed 所列七个符号在 Go 源中确为零命中，生产侧删除成立；这一块是随 03.302 退役用例留下的死代码。处置：删除该死块，保留 assertCutKeepsItsIntervalReadable 的否定守卫。
- O6 CHANGELOG。第 13 行写“行为锚（本轮未运行，代码批次自证）”，与 ledger.tsv 的 16 叶凭据不符。第 22 至 24 行的 bounded-hot-log 条目仍以现行口径描述封段、manifest 与 archive_root，且没有“已被取代”横幅；第 17 行的横幅只覆盖上一条。处置：提交前更正第 13 行，并为该条目补横幅。
- O7 错误与测试口径。ErrJournalLegacyLayout 的文案只称 retired shard layout，却同时用于共享 journal 与封段布局，配置了旧共享根的用户读到的是不相干的病因。TestSessionWALRejectsLegacyRoot 以错误文案的子串判定，没有用 errors.Is。TestBatchRejectsCrossSessionOwner 落在 memory/ledger/archive_read_test.go，而 archive_read.go 现在只余文件槽与三态错误的定义。处置：另立措辞与归位清理。
- O8 缓存与句柄。history 的已确认身份集按会话 range 各持一份，不跨会话共享；失效条件是同一文件、同一大小、同一 mtime，成功追加后由 confirmAppended 推进。指纹本身未发现缺口，缺口在 F1 所述的失败追加。句柄的取与放在 commitOwnRange、appendOrderedOwnRange、readOwnRange、keysOwnRange、namespacesOwnRange 五处成对，walks 与 pendingCut 以 defer 释放，未发现绕过取回而使用句柄的路径。未对照项：长驻只读视图重新取回句柄后不读取其后追加的帧，基线是否相同本审没有核对。

## 五、changed 核对

- 旧机器：任务点名的七个符号与补充的八个符号在全部 Go 源中零命中；openspec 之外只有 CHANGELOG.md 的历史条目命中。archive.go、hot_shrink.go、journal_segment.go、migrate.go 与三个 scripts 工具已不在树上。测试侧残留见 O5。
- 新机制在场：history.log 的文件名常量在 session_journal.go:40；Scope、Session、Framework 与 ErrScopeMissing 在 api/durable/fact_log.go:40 至 76；RequiredFacts 在 api/event/checkpoint.go:59 与 runtime/state/checkpoint.go:106 的 SessionMaterial。
- 叶与台账：validate.sh leaf status 报 16 叶全勾，与四域 tasks.md 一致。/tmp/claims-f2.log 为 77 PASS、0 FAIL。台账各叶凭据行的树哈希早于当前树，编排者跑 leaf guard 时会重跑并追加凭据，该命令会写 ledger.tsv。

## 六、探针来源

- 历史切换探针：memory/ledger 包外测试，经包内桥接函数取得切换接缝。接缝注入的桥接在 appendHistory 中先以 appendSessionHistoryFile 写入 data 的前半份，再返回错误。内核短写的桥接在真实追加前后调用 syscall.Setrlimit 设置与恢复 RLIMIT_FSIZE。测试序列为：提交 old-a，带故障提交首个 checkpoint，读取，提交第二个 checkpoint，读取，开只读视图读取，关闭后带写权限重开并读取。
- 锚走查竞态探针：assembly 包内测试，复制 TestAnchoredRebuildReplaysTheTail 的测试体，一份在首次提交前调用 stopCheckpointFiler，一份在走查前调用，各记录两个 Decoded 读数。
