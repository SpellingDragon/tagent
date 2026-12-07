# 审核包络 r13（F 阶段末轮，派发前冻结）

- changed: 16 叶实施维持不变；round-12 后新增——`identities()` 对历史日志断尾的处置（写权截到整帧并重建确认集、读权具名拒）、切换接缝新增 `partial-history` 步与判别锚 `TestSessionWALSwitchPartialHistoryAppendKeepsFacts`（并入 03.302 叶命令与 C7）；O4 四处注释屏障化（携带数据而无范围的批已被 `ErrScopeMissing` 拒）、O5 `checkpoint_test.go` 尾部封段/manifest 死族删除、O6 CHANGELOG 凭据行更正与两条“已被取代”横幅、O7 `ErrJournalLegacyLayout` 文案覆盖三布局且测试改 `errors.Is`；wiki/GLOSSARY 六步序、会话 range 四句柄操作间释放、关闭判据（切片材料＋驻留事实＋切点后尾部）三条实质陈述补入；lint rc=0、claims f 77 PASS/0 FAIL、变异 14/14
- invariants:
  - a 类型化范围先于落盘
  - b 单会话原子提交
  - c 状态切片与恢复时序
  - d 有效事件与安全 WAL 替换（含历史确认步骤内部分写入后的重试不丢已提交事实）
  - e 恢复无外部副作用
  - f EventID 定位与计数不分叉（含断尾重开后的定位读）
  - g 跨会话义务与按 TaskID 的来源定位
  - h 查询授权不变
  - i 完整生命周期成本
  - j 旧根拒绝
- exclusions: 真实运行数据、旧根迁移（零兼容：拒开）、整体 Host 性能、提交/推送/归档（F4 另行执行）；O1–O3 负载型红（宿主并行争用所致 120s 预算型，隔离/整包独占已绿）与 O7 归位清理不纳入放行判据，按观察另立
- stop: 范围无法接线、锚与机制脱节、红证非行为失败、pending 锚无判别变异、断尾修复无判别变异即停
- probe-budget: 每不变量至多三个代表（15 叶命令级锚＋claims 抽查击杀＋gofmt/vet）；同根因合并

- a：复跑 01.101/01.103 代表锚，读 session_journal.go 的范围拒绝与 fact_log.go 的 Scope 契约
- b：复跑 TestSessionCommitFailureIsAtomic 与 TestBatchDeletesNameTheirRange，核对屏障失败语义
- c：复跑 TestSessionRecoveryKeepsUncheckpointedSibling 与 TestSessionCheckpointKeysCarryContentIdentity
- d：复跑六条切换正锚与判别锚 TestSessionWALSwitchPartialHistoryAppendKeepsFacts；在隔离副本去掉 identities 的短尾守卫，该锚必红；复现 round-12 探针序列（半写→同会话重试→进程内/只读/写权重开），全部事实按身份可读
- e：复跑 TestRecoveryCompletesBeforeDeliveryRetries 与 TestReplayFiresNoSettleDuringRebuild
- f：复跑 TestSessionIdentityRead、TestSessionHistoryReadPreservesFacts、TestSessionHistoryMissingAndCorruptAreDistinct，核对断尾重开后 held=true
- g：复跑 02.201 叶命令与 TestUnscopedDeliveryUsesOneOwner
- h：复跑 TestSessionQueryPreservesAuthorization 与 TestFrameworkReadsStayInTheirRange
- i：复跑 TestSessionWALCostFollowsActiveWork 与 TestSessionNavigationResidentIsBounded；Soak 引台账复跑凭据
- j：复跑 TestSessionWALRejectsLegacyRoot；在隔离副本应用 C9 击杀
