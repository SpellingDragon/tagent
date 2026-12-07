verifier: general-purpose（独立只读验证者，F 阶段 round-13；不是实施者，未参与本变更实施；除本报告外未改仓库任何文件，未提交、未推送、未联网，未访问 examples/wechat-bot/.wechat-config/data）
scope: 复验 round-12 frontier（会话 WAL 切换的历史确认步骤发生部分写入后，同会话下一个 checkpoint 的重试不丢已提交事实、历史读不分叉）与 O4–O7 的在场处置；按冻结包络 a 至 j 复跑代表锚并读证机制；A3 在 /tmp 隔离副本去掉 identities 短尾守卫做判别变异，A4 复现 round-12 探针序列十次；核对 claims 凭据（/tmp/claims-f-final.log、ledger.tsv 的 03.302 行、mutations/C7.patch）与 gofmt/vet。
inputs: openspec/changes/recovery-coverage-and-archive-costs/acceptance/verification/round-13-envelope.md（哈希当场核对）、round-12.md、round-12-envelope.md、ORCHESTRATION.md 的 r84 至 r87、acceptance/ledger.tsv、acceptance/claims.tsv、acceptance/mutations/C7.patch 与 C9.patch、acceptance/red/switch-initial.txt 首部、/tmp/claims-f-final.log；源码 memory/ledger/{session_journal.go, session_journal_test.go, journal.go, journal_kv.go, journal_kv_test.go, session_navigation.go, archive_read.go, archive_read_test.go, config.go, journal_test.go}、api/durable/fact_log.go、api/config/config.go、assembly/{unanswered_chain.go, checkpoint.go, checkpoint_test.go, host_delivery_checkpoint.go, read.go, host_delivery_checkpoint_test.go, read_test.go, checkpoint_real_test.go}、runtime/state 与 tests/integration/host 的台账行、CHANGELOG.md、docs/wiki/memory/memory-architecture.md；隔离副本与日志：/tmp/r13-copy、/tmp/r13-pristine/session_journal.go、/tmp/r13-mut.json、/tmp/r13-probe-mut.json、/tmp/r13-probe-green.json、/tmp/r13-c9.json、/tmp/r13-c7.json。树指纹：HEAD a92f245bcd54bfd3bde178f83da9964857217747；未暂存 diff sha256 d261a5a4e1eda33bf6f2fe7f692d9af566a6038164c287f54c85034e0e49e2ad（只含 openspec acceptance 三文件），暂存 diff sha256 9d657daeb28dc511476d5fbb93b4546ef49501cc3248c0b60b9490a196388211；未跟踪文件只有 round-13-envelope.md。
not-given: 全量 go test ./...、15 叶命令全量（只按包络 probe-budget 复跑代表锚）、TestSoakContinuity 与 TestQuiesceUnsettledSingleSource 的实际复跑（引 ledger 03.305 的 2026-12-07T20:56:56 与 2026-12-08T00:15:18 两行 exit 0）、O1 至 O3 三条负载型红的争用复现（包络排除其放行判据，按观察另立）、bash scripts/lint.sh 全门（只跑 gofmt 与三包 go vet；lint rc=0 引编排者 r87 凭据）、claims f 脚本重跑（只读既有日志，并在隔离副本独立击杀 C7 与 C9）、真实运行数据、旧根迁移、提交与推送与归档（F4 另行执行）。
envelope: acceptance/verification/round-13-envelope.md sha256=e4c7c88ad749e009fa5dea0fbc0129c71177a4db18432e789644d1dd671e574a
frontier: 空
observations: O1 至 O3 维持既有负载型定性（包络排除）；O4 四处注释改正在场；O5 热日志平台死族已删且否定守卫在场；O6 CHANGELOG 凭据行与两条已被取代横幅在场；O7 文案覆盖三布局、测试改 errors.Is，归位清理维持另立仅记录；O8 残余风险说明不变；本轮无新增观察。
convergence: envelope-covered=yes;prior-root-causes=closed;frontier=empty;observations=disposed
verdict: 放行
commands:
- `shasum -a 256 openspec/changes/recovery-coverage-and-archive-costs/acceptance/verification/round-13-envelope.md` → exit 0（输出 e4c7c88ad749e009fa5dea0fbc0129c71177a4db18432e789644d1dd671e574a，与指针一致）
- `go test ./memory/ledger -run '^TestSessionWALSwitchPartialHistoryAppendKeepsFacts$' -count=1 -v`（A2 判别锚，仓库树）→ exit 0，`--- PASS: TestSessionWALSwitchPartialHistoryAppendKeepsFacts (0.27s)`
- `rsync -a --exclude='.git' --exclude='.wechat-config' ./ /tmp/r13-copy/` 并 `cmp memory/ledger/session_journal.go /tmp/r13-copy/memory/ledger/session_journal.go` → exit 0（副本与工作树字节一致）
- `go test ./memory/ledger -run '^TestSessionWALSwitchPartialHistoryAppendKeepsFacts$' -count=1 -v`（/tmp/r13-copy 基线）→ exit 0
- python3 就地删除 identities 短尾守卫块（/tmp/r13-copy/memory/ledger/session_journal.go，写入后 grep 计数确认）→ exit 0（mutation-applied）
- `go vet ./memory/ledger`（变异版）→ exit 0（变异仍可编译）
- `go test ./memory/ledger -run '^TestSessionWALSwitchPartialHistoryAppendKeepsFacts$' -count=1 -json -timeout=120s`（变异版，A3 判别）→ exit 1，测试级 failed=1 passed=0
- `cp /tmp/r13-pristine/session_journal.go memory/ledger/session_journal.go` 后 `cmp` 对 pristine 与对仓库源两向 → exit 0（还原字节一致）
- `go test ./memory/ledger -run '^TestSessionWALSwitchPartialHistoryAppendKeepsFacts$' -count=1 -v`（还原后）→ exit 0
- `go test -vet=off ./memory/ledger -run '^TestR13PartialHistoryProbe$' -count=10 -v -timeout=300s`（A4 探针，/tmp/r13-copy）→ exit 0（10 次全部 PASS）
- 同探针在重新施加守卫删除的变异版上 `go test -vet=off ./memory/ledger -run '^TestR13PartialHistoryProbe$' -count=1 -json -timeout=120s` → exit 1，测试级 failed=1（探针落在被修路径上）
- 再次 `cp` 还原并 `cmp` → exit 0；同探针 `-count=10 -json` → exit 0（pass=10 fail=0）
- `go test ./memory/ledger ./assembly -run '^(TestSessionWALSwitchKeepsOneActiveFile|TestSessionWALSwitchFailureKeepsOldFile|TestSessionWALSwitchFaultsKeepLastGoodWAL|TestSessionWALSwitchPartialHistoryAppendKeepsFacts|TestSessionWALConsumersRemainConnected)$' -count=1 -v`（叶 03.302）→ exit 0，五个锚测试级 PASS
- `go test ./assembly -run '^(TestSessionRetentionKeepsRequiredFacts|TestTaskCheckpointDoesNotPinWholeHistory)$' -count=1 -v`（叶 03.301 的 d 两条）→ exit 0
- `go test ./memory/ledger -run '^(TestBatchRejectsCrossSessionOwner|TestTierFactsUsesTaskSourceSession|TestSessionWALRejectsOtherSessionFact)$' -count=1 -v`（叶 01.101，a）→ exit 0
- `go test ./memory/ledger ./assembly -run '^(TestFrameworkReadsStayInTheirRange|TestSessionQueryPreservesAuthorization|TestSessionIdentityRead|TestBatchRejectsCrossSessionOwner)$' -count=1 -v`（叶 01.103，a/h）→ exit 0
- `go test ./memory/ledger -run '^(TestSessionCommitFailureIsAtomic|TestBatchDeletesNameTheirRange)$' -count=1 -v`（b）→ exit 0
- `go test ./memory/ledger ./assembly -run '^(TestSessionRecoveryKeepsUncheckpointedSibling|TestSessionCheckpointKeysCarryContentIdentity)$' -count=1 -v`（c）→ exit 0
- `go test ./assembly -run '^(TestRecoveryCompletesBeforeDeliveryRetries|TestReplayFiresNoSettleDuringRebuild|TestRecoveryResumesInterruptedRetry)$' -count=1 -v`（e）→ exit 0
- `go test ./memory/ledger -run '^(TestSessionHistoryReadPreservesFacts|TestSessionNavigationDamageIsNotAbsence|TestSessionHistoryMissingAndCorruptAreDistinct|TestSessionIdentityRead)$' -count=1 -v`（叶 03.304，f）→ exit 0
- `go test ./runtime/state ./assembly -run '^(TestTasksRestoreFromTheirSourceSession|TestTaskRestoreBoundedByCheckpoint|TestTaskLookupDoesNotScanEverySession|TestTaskSourceIndexSurvivesHalfFailure|TestUnscopedDeliveryUsesOneOwner)$' -count=1 -v`（叶 02.201，g）→ exit 0
- `go test ./memory/ledger -run '^(TestSessionWALCostFollowsActiveWork|TestSessionNavigationResidentIsBounded)$' -count=1 -v`（i）→ exit 0，`TestSessionWALCostFollowsActiveWork (19.68s)`
- `go test ./memory/ledger -run '^TestSessionWALRejectsLegacyRoot$' -count=1 -v`（j）→ exit 0
- 隔离副本 `patch -p1 --dry-run` 后应用 C9.patch → exit 0；`go test ./memory/ledger -run '^TestSessionWALRejectsLegacyRoot$' -count=1 -json -timeout=120s`（变异版）→ exit 1，测试级 failed=1
- 反向应用 C9.patch → exit 0；`cmp /tmp/r13-pristine/session_journal.go /tmp/r13-copy/memory/ledger/session_journal.go` → exit 0；还原后同锚复跑 → exit 0
- 隔离副本应用 C7.patch → exit 0；`go test ./memory/ledger -run '^(TestSessionWALSwitchKeepsOneActiveFile|TestSessionWALSwitchPartialHistoryAppendKeepsFacts)$' -count=1 -json -timeout=120s` → exit 1，测试级 failed=2（两个测试均红）
- 反向应用 C7.patch → exit 0；`cmp` 还原一致 → exit 0
- `grep -c '^PASS ' /tmp/claims-f-final.log` 与 `grep -c '^FAIL ' /tmp/claims-f-final.log` → exit 0，读数 77 与 0；`grep -n 'C7' /tmp/claims-f-final.log` → exit 0，五行含变异击杀 failed=1
- `gofmt -l .` → exit 0（输出为空）；`go vet ./memory/ledger ./assembly ./runtime/state` → exit 0
- `grep -rnE 'runHotLogPlateau|hotLogManifestOf|hotLogLogSamples|hotLogPercentile|hotLogArchiveArtifacts|hotLogPhysicalBytes|hotLogDirectoryBytes' --include='*.go' .` → exit 1（零命中，O5 期望如此）
- `git diff | shasum -a 256`、`git diff --cached | shasum -a 256`、`git rev-parse HEAD` → exit 0（树指纹见 inputs）
- `python3 /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/verify.py openspec/changes/recovery-coverage-and-archive-costs f` → exit 0

# Round-13 独立验证报告（F 阶段末轮复验）

## 一、结论

verdict 放行。round-12 的唯一 blocker 落在不变量 d/f：历史确认步骤部分写入（断帧）后，同会话下一 checkpoint 的重试把记录续写在断帧之后并完成 rename，运行期历史读全答 ErrArchiveCorrupt，写权重开时 history.log 被截到 0 字节。本轮在不变量 d 上复验到修复：`identities()` 遇短尾时写权视图截到最后一个完整帧并按截后内容重建确认集、读权视图具名拒，重试不再落在断帧之后。判别锚 `TestSessionWALSwitchPartialHistoryAppendKeepsFacts` 在仓库树与 /tmp 副本上均 PASS；在副本上去掉该守卫后锚变红（测试级 failed=1），还原后字节一致且复绿。round-12 的探针序列（半写、重试、进程内读、只读视图、写权重开）在副本上十次全部读到 old-a 与两个 checkpoint 且历史日志以整帧结尾；同一探针在变异版上红。O4 至 O7 已按 r84 至 r87 处置并在场，O1 至 O3 维持既有负载型定性，O8 维持残余风险说明。代表锚按包络 a 至 j 复跑全部 exit 0；gofmt 与三包 vet 干净；claims f 77 PASS/0 FAIL，C7 与 C9 的变异击杀经本审在隔离副本独立复核。

## 二、逐不变量核对

| 不变量 | 复跑的代表锚（测试级） | 机制读证 |
|---|---|---|
| a 类型化范围先于落盘 | 01.101 三锚 PASS；01.103 四锚 PASS；TestBatchDeletesNameTheirRange PASS | api/durable/fact_log.go:40-102（Scope 只有会话与框架两构造器，零值 Validate 答 ErrScopeMissing:74-76，不完整地址答 ErrScopeIncomplete:83-86）；memory/ledger/session_journal.go:91-107（rangeKeyOfBatch 在开任何 range 之前先按 carriesData 拒绝无范围数据批）；session_journal_test.go:122-150（无范围 delete 被 ErrScopeMissing 拒且键未动） |
| b 单会话原子提交 | TestSessionCommitFailureIsAtomic PASS；TestBatchDeletesNameTheirRange PASS | memory/ledger/journal_kv.go:325-344（一帧一批；屏障失败答 ErrCommitUncertain 且不发布；同批重试不二次发布） |
| c 状态切片与恢复时序 | TestSessionRecoveryKeepsUncheckpointedSibling PASS；TestSessionCheckpointKeysCarryContentIdentity PASS | assembly/checkpoint.go:1193 与 1211 的 noteSessionCheckpointCut 按 partition 加 session 逐链记切点；会话 checkpoint 键取内容身份（session_journal.go:996-1046 的 sessionCheckpointCutOf 按索引条目声明的类型与会话识别，不解析键拼写） |
| d 有效事件与安全 WAL 替换 | 六条正锚 PASS（KeepsOneActiveFile、FailureKeepsOldFile、FaultsKeepLastGoodWAL、ConsumersRemainConnected、RetentionKeepsRequiredFacts、TaskCheckpointDoesNotPinWholeHistory）；判别锚 TestSessionWALSwitchPartialHistoryAppendKeepsFacts PASS；A3 变异红；A4 探针十次绿 | memory/ledger/session_journal.go:1339-1350（短尾守卫：整帧校验不符即拒；短尾在写权视图截到 walk.complete 并置 confirmedHeld=false 后递归重建，只读视图 archiveCorruptOf 具名拒）；1521-1604（切换六步：确认历史→写临时件→同步→弃派生索引→rename→目录同步，失败答 ErrCommitUncertain 且保留最后良好 WAL）；1406-1425（接缝六步，含 partial-history 半写步）；anchor 定义 session_journal_test.go:262-320 |
| e 恢复无外部副作用 | TestRecoveryCompletesBeforeDeliveryRetries PASS；TestReplayFiresNoSettleDuringRebuild PASS；TestRecoveryResumesInterruptedRetry PASS | assembly/host_delivery_checkpoint.go:320 的 restoreDeliverySlice 只登记义务，驱动在完成点之后；assembly/unanswered_chain.go:28-56 的判定读两份账户、读不成答错不答窗口（:31-36 的 switch） |
| f EventID 定位与计数不分叉 | TestSessionIdentityRead PASS；TestSessionHistoryReadPreservesFacts PASS；TestSessionHistoryMissingAndCorruptAreDistinct PASS；TestSessionNavigationDamageIsNotAbsence PASS；A4 探针的只读视图与写权重开读全绿 | memory/ledger/session_navigation.go:49-80（readHistoryFrames：短尾为未完成、整帧校验不符为 damage）；:140-176（按槽换代重读快照）；session_journal.go:1222-1252（locate/read 三态不折叠）；断尾重开后的定位读经 A4 探针实证 |
| g 跨会话义务与按 TaskID 的来源定位 | 02.201 四锚 PASS；TestUnscopedDeliveryUsesOneOwner PASS | runtime/state 的来源索引与具名修复（02.201 命令覆盖）；assembly/host_delivery.go:701 与 2134/2186 的空 Agent 归一化 |
| h 查询授权不变 | TestSessionQueryPreservesAuthorization PASS；TestFrameworkReadsStayInTheirRange PASS | assembly/read.go:138 的 queryPartitionsOf 按声明命名空间裁分区；框架范围只读经 tier_facts 绑定读面 |
| i 完整生命周期成本 | TestSessionWALCostFollowsActiveWork PASS（19.68s）；TestSessionNavigationResidentIsBounded PASS；Soak 引台账（03.305 两行 exit 0） | memory/ledger/session_journal.go:945-963 的 heldRanges 只报已开 range；journal_kv.go:215-249 的 keysOwnRange 只读索引；:762-775 的 hotStatesLocked 让历史走查每键一次点探；journal.go:2984 的 release 与 :3006 的 acquire（SameFile 与 size 校验） |
| j 旧根拒绝 | TestSessionWALRejectsLegacyRoot PASS；C9 变异在隔离副本被击杀（failed=1） | session_journal.go:138-146（根下 kv 目录即拒，具名 ErrJournalLegacyLayout）；memory/ledger/config.go:136-169（共享 journal、封段 segments、shard_*.json 三布局文案与拒绝） |

## 三、Frontier 复验详节（round-12 blocker 是否闭合）

### A1 机制（memory/ledger/session_journal.go）

1. `identities()`（1311-1360）先取历史文件的当前槽（`archiveFileSlotAt`，archive_read.go:51-60），槽命中即答确认集副本（1325-1327）。槽由同文件、大小、mtime 三元构成（archive_read.go:40-47），一次追加即改变大小，旧集不会被拿来续写。
2. 读文件后走 `readHistoryFrames`（session_navigation.go:49-80）：整帧校验不符或声明超界是 damage（往返 ErrArchiveCorrupt）；末帧声明字节多于文件所余只是短尾，`complete` 停在最后完整帧、`damage` 为 nil。
3. 短尾守卫（1340-1350）：读权视图（无写权）以 `archiveCorruptOf` 具名拒为 ErrArchiveCorrupt；写权视图先 `os.Truncate(path, walk.complete)` 截到最后完整帧，置 `confirmedHeld=false` 后递归重读，确认集按截后内容重建。
4. 因此同会话下一 checkpoint 的重试（journal_kv.go:344 写明这是设计的重试路径）在 `switchSessionWALLocked`（1533-1604）里读到的确认集不含断帧，追加（1570）落在最后完整帧之后，随后写临时件、同步、弃派生索引、rename、目录同步；历史日志以整帧结尾。
5. 缓存不污染：追加失败路径不调用 `confirmAppended`（1373-1389），确认集与其槽仍指追加前状态；下一次调用槽不符即重读并复走守卫。截断后递归前先置 `confirmedHeld=false`，杜绝以旧集短路。
6. 重开语义对齐：`openSessionHistory`（1197-1220）对写权视图同样截尾并具名报告，只读视图报告不断言；`identities()` 与重开对断尾给出同一处置。

### A2 判别锚

`go test ./memory/ledger -run '^TestSessionWALSwitchPartialHistoryAppendKeepsFacts$' -count=1 -v` → exit 0，`--- PASS`（0.27s）。锚定义在 session_journal_test.go:262-320：提交 old-a 与首个 checkpoint，接缝 `partial-history` 步写前半份并报错，断言 (FactUncertain, ErrCommitUncertain) 且 old-a 与首 checkpoint 可读；清故障后提交下一 checkpoint（重试）并断言四个事实全部可读、history.log 非空且 `HistoryWholeBytes(body)==len(body)`；带写权重开后四个事实仍全部可读。

### A3 判别变异（/tmp 隔离副本）

副本 `/tmp/r13-copy` 由 rsync 工作树排除 .git 与 examples/wechat-bot/.wechat-config 得到，`cmp` 确认 session_journal.go 与工作树字节一致。变异为删除 1340-1350 的整块守卫（连同读权拒与截短尾），恢复为直接按既有字节读文件并建确认集。

- 变异版 `go test ./memory/ledger -run '^TestSessionWALSwitchPartialHistoryAppendKeepsFacts$' -count=1 -json -timeout=120s` → exit 1，测试级 failed=1。记录原文（临时根已缩写）：`session_journal_test.go:297: the retried switch read old-a = held=false err=memory: the stated record is not readable as one statement: the history log …/sessions/agent-a/session-a/history.log states the checksum 3392172346 of the frame at the byte 1176 beside the 4179328150 its bytes carry, want the fact the torn tail must not lose`。
- 还原：`cp /tmp/r13-pristine/session_journal.go` 后 `cmp` 对 pristine 与对仓库源两向一致；还原后同锚复绿（exit 0）。
- 结论：该锚对“短尾守卫”具判别力，round-12 的失败形态在变异版上原样重现，修复承担了该判别。

### A4 探针序列（/tmp 副本，包内桥接，仓外文件）

探针文件 `/tmp/r13-copy/memory/ledger/round13_probe_test.go`（包 ledger_test，只存在于副本）。序列与 round-12 相同：提交 old-a → 接缝 `partial-history` 半写提交首个 checkpoint（断言 ErrCommitUncertain 与 FactUncertain，并读 old-a 与首 checkpoint）→ 进程内读 → 提交第二个 checkpoint（重试）→ 进程内读三事实 → 另开只读视图读三事实 → 关闭写视图后读 history.log 断言整帧结尾 → 带写权重开读三事实并再断整帧。

- 十次记录：`-count=10 -v` → exit 0，十行 `--- PASS`，每次 0.14 至 0.52 秒。
- 同一探针在重新施加守卫删除的变异版上 → exit 1，failed=1，记录原文：`round13_probe_test.go:62: in process after the retry: read old-a = held=false err=memory: the stated record is not readable as one statement: …`。说明探针确实落在被修路径上，不是旁路观察。
- 结论：round-12 的三处症状（进程内历史读 ErrArchiveCorrupt、只读与重开时事实丢失、history.log 截到 0 字节）在当前树均不再出现。

## 四、Observations（O1 至 O8 复核结果）

- O1 负载型红，TestUnsettledDeliverySurvivesRestart。维持 round-12 定性：120 秒 ctx 下逐条提交的成本由 fsync 延迟决定，隔离复跑已绿，包络排除放行判据，另立。本轮未在争用下复跑，以免自造负载红；ledger 03.301 的 2026-12-08T02:02:00 行 exit 0。
- O2 负载型红，TestAnchoredRebuildReplaysTheTail 的 anchored 小于 full 断言依赖后台 checkpoint filer 的时序，维持既有测试竞态定性，另立。本轮未复跑。
- O3 Soak 首跑红。引 ledger 03.305：2026-12-07T20:39:29 与 20:48:18 两行 exit 1（120 秒启动窗），20:56:56 与 2026-12-08T00:15:18 两行 exit 0。维持既有预算型定性；O1 与 O3 同根因合并。
- O4 已处置且在场。四处注释均改为“只有不携带数据的屏障批落入根自有日志”：session_journal.go:6-7（“a batch of no key lands in”）、91-107（rangeKeyOfBatch 文档明写携带数据而无范围的批被拒）、493-497（Commit 文档“a barrier of no key lands in the root's own log”）、memory/ledger/config.go:45-51（“the WAL a barrier of no key lands in”）。行为由 TestBatchDeletesNameTheirRange 钉住（PASS）。
- O5 已处置且在场。七个符号（runHotLogPlateau、hotLogLogSamples、hotLogPercentile、hotLogManifestOf、hotLogArchiveArtifacts、hotLogPhysicalBytes、hotLogDirectoryBytes）全仓 grep 零命中（exit 1）；`assertCutKeepsItsIntervalReadable` 保留在 assembly/checkpoint_test.go:5137-5161，否定守卫在 :5139-5141（root 下 `kv/segments` 必须不存在，残留即 Fatal）。
- O6 已处置且在场。CHANGELOG.md:13 自查方法段内含“行为锚（16 叶凭据见 acceptance/ledger.tsv；claims 变异击杀 14/14）”，与 ledger 16 叶凭据与 claims 日志一致；两条“已被取代”横幅在 CHANGELOG.md:16（checkpoint-driven-retention 条目）与 :22（bounded-hot-log 条目），正文按当时事实保留。
- O7 已处置且在场。ErrJournalLegacyLayout 的文档（memory/ledger/config.go:136-140）覆盖共享 journal、封段、分片三布局；三处拒绝点分别在 session_journal.go:138-146（根下 kv 共享目录）、config.go:150-169（segments 目录与 shard_*.json）。测试以 errors.Is 判定：journal_test.go:427、445、471 与 session_journal_test.go:481。归位清理（TestBatchRejectsCrossSessionOwner 仍在 memory/ledger/archive_read_test.go:26-32，而 archive_read.go 只余文件槽与三态错误）按“另立”处置，此处仅记录。
- O8 残余风险不变。确认集按会话 range 各自持一份（session_journal.go:1161-1187 的 confirmed 与其槽），失效条件为同文件、同大小、同 mtime，成功追加由 confirmAppended 推进、截尾后置 invalid 重读；句柄取放在 journal_kv.go:172/227/265/359/511/683 与 session_journal.go:692/905 成对（defer drop），walks 与 pendingCut 以 defer 释放。round-12 列出的未对照项（长驻只读视图重取句柄后不读其后追加帧）本轮未展开，维持说明。

## 五、changed 抽查与台账

- 03.302 叶行：最新三行（2026-12-08T00:06:44、00:15:39、02:02:03）的命令已含 `TestSessionWALSwitchPartialHistoryAppendKeepsFacts`，本审以该命令原样复跑 exit 0。
- claims：/tmp/claims-f-final.log 为 77 PASS、0 FAIL；C7 五行齐（非空转、用例声明、绿、红日志在档、变异击杀 failed=1）。claims.tsv 的 C7 行 test 列为新锚、command 列含新锚，mutation 列指向 acceptance/mutations/C7.patch；该 patch 内容为 sessionWALRetainedFrames 的保留集翻转为全保留（`for idx := at` 改 `for idx := 0`），本审在隔离副本应用后 C7 命令测试级 failed=2，反向应用后字节一致。C7 行引用与补丁一致。
- C9：envelope 的 j 要求在隔离副本击杀；本审应用 C9.patch（rejectLegacyRootLayout 改恒 nil）后 TestSessionWALRejectsLegacyRoot failed=1，反向归还后 cmp 一致。
- 文档面抽查：docs/wiki/memory/memory-architecture.md:156 已写明历史日志切换“追加前先截短尾——写权视图截到整帧并重建已确认身份集，读权视图具名拒绝”，并锚名 TestSessionWALSwitchPartialHistoryAppendKeepsFacts；:160 含句柄预算（四句柄操作间释放、按需重取）、定位读三态与关闭判据“切片材料＋驻留事实＋切点后尾部”；“六步”措辞在 memory-architecture.md 与 docs/GLOSSARY.md 各一处，与 r87 所述的六步序一致。
- 树面：HEAD a92f245b；O5 的七个死符号零命中；gofmt -l 空输出，三包 vet exit 0。

## 六、成色与边界

- 本轮全部结论来自当前工作树（HEAD a92f245b 加暂存与未暂存改动）的读证与实跑；未依赖实施者叙述，未访问禁入目录，未在仓库内做任何实验或改写。变异与探针只在 /tmp/r13-copy 副本上执行，仓库内 `session_journal.go` 的两次 cmp 均确认未被触碰。
- 包络 probe-budget 内的面已覆盖：每不变量不超过三个代表命令；同根因合并（O1 与 O3）。
- 未独立复跑的面已在 not-given 如实列出；其中 Soak、全量测试与 lint 全门引台账与编排者凭据，成色标注为“引据”而非“本审实测”。
- 测试并发会制造负载型红：本审的命令按包执行、同一时刻最多两个短命令并行，未出现任何红；无负载型红需要归因。
