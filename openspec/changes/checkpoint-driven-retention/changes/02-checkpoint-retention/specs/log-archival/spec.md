## REMOVED Requirements

### Requirement: 段时间只用于 age 选择（02.205）

**Reason**: `archive_max_age` 键删除。归档候选不再按段时间筛选，候选是除最新封段外的全部封段。

**Migration**: 无需迁移。已入 manifest 的段不受影响；未入 manifest 的封段在下一次 checkpoint 批后搬走。

### Requirement: 超界只请求提前 cut（02.207） [C1]

**Reason**: 字节预算退役 [C1]，不存在“超界”这一观测，提前 cut 的请求源随之消失。

**Migration**: 封段只随 checkpoint 批，见 `hot-log-bounds` 的 ADDED「封段随 checkpoint 批且热窗保留一代」。

## MODIFIED Requirements

### Requirement: 活体维护在 cut 后自行收敛（02.206）

真实 cut 封段之后，同一次提交 SHALL 在持锁状态下迁出可搬段、收缩热索引、关闭旧热文件并重开，使后续追加落到新热文件；MUST NOT 在 cut 提交路径之外另立搬迁入口，MUST NOT 在提交内取装配锁或重入提交。可搬段 SHALL 是除最新封段外、尚未写入 manifest 的全部封段，MUST NOT 以字节预算或段时间筛选。

开档 SHALL 依 manifest 的最新 watermark 代增量收敛未完成的结构工作。稳态开档只校验该代段字节数与存在性，MUST NOT 扫描归档正文、读取归档段索引内容或复算摘要；崩溃残留仍有已陈述热副本或待收缩 journal 前缀时，删除最后良好副本前 SHALL 对对应本代段／索引复算摘要，同尺寸损坏 SHALL 报 `ErrArchiveCorrupt` 并保留热字节，且 MUST NOT 扫描既有归档代。全量摘要校验 SHALL 只属搬迁恢复路径与读取该段/索引的时机。

维护失败 SHALL 分类上报：屏障已过、事实已落而维护未完成者 SHALL 报提交不确定（`ErrCommitUncertain`），已落值 SHALL 保持发布，同一视图 SHALL 可继续读取；active walk 导致的维护 pending SHALL 拒绝后续 Commit，直到 walk 结束完成维护。不可恢复者 SHALL 具名拒后续提交与读取（`ErrJournalMaintenanceFailed`），直到关闭并重开。

#### Scenario: cut 提交维护活体热卷

- **WHEN** 一次由 checkpoint 批触发的真实 cut 提交后存在可搬段
- **THEN** 同一提交 SHALL 完成搬迁与收缩并重开热文件，后续追加 SHALL 落在新文件（`TestCutCommitMaintainsLiveJournal`）
- **AND** 同一视图继续提交与按身份读 SHALL 正常

#### Scenario: 开档增量收敛不预扫

- **WHEN** manifest 已陈述段而热副本或待收缩前缀仍在
- **THEN** 开档 SHALL 先对对应归档段／索引复算摘要，再删除热副本或收缩；同尺寸损坏 SHALL 保留唯一良好热副本（`TestBootArchiveConvergenceRefusesToDeleteHotCopyBehindCorruptArchive`、`TestBootArchiveConvergenceRefusesToShrinkLogBehindCorruptArchive`）
- **AND** 稳态无热副本时 SHALL 只按结构与字节数收敛，MUST NOT 在开档期复算归档段摘要（`TestBootConvergesArchiveWithoutPrescan`）

#### Scenario: 维护失败后可续或拒后续

- **WHEN** 屏障后维护失败
- **THEN** 可恢复失败 SHALL 报 `ErrCommitUncertain`，已落值不撤回，同一视图可继续读取（`TestJournalMaintenanceRecoveryKeepsViewUsable`、`TestSealFailureKeepsCommittedValuePublished`）
- **AND** active walk 的 deferred 维护 SHALL 报 `ErrCommitUncertain`，pending 期间的后续 Commit SHALL 以具名 `ErrArchiveMaintenancePending` 拒绝，walk 结束完成维护后才可继续提交
- **AND** 不可恢复失败 SHALL 具名拒后续工作，关闭并重开 SHALL 一致（`TestJournalMaintenanceFailureRefusesFurtherWork`）

### Requirement: 搬迁与收缩有生产消费者（02.208）

搬迁与收缩 SHALL 由真实提交路径驱动，MUST NOT 只由测试直调内部函数；写权开档的根无论是否显式声明 `archive_root`，其第二个 checkpoint 批的 cut SHALL 在同一提交内写出非空 manifest 并收缩热卷（第一个批只封段，无可搬段）。只读视图不封段、不搬迁。

重开 SHALL 让归档键与新热键都按身份读回原文与原提交序；该闭环 SHALL 有真实入口锚，MUST NOT 以内部 helper 的调用结果代替。

#### Scenario: 真实提交路径驱动搬迁

- **WHEN** 写权开档（缺省派生的归档根），经真实提交入口连续两个 checkpoint 批
- **THEN** 第二个批的 cut SHALL 自动写 manifest 并收缩 journal，MUST NOT 由测试直调搬迁（`TestCommitCutDrivesArchiveAndShrink`）
- **AND** 同视图继续提交新事件后，旧归档键与新热键 SHALL 均按身份读回

#### Scenario: 重开仍可读

- **WHEN** 结束运行后以同一配置重开该根
- **THEN** 归档键与新热键 SHALL 仍逐字节可读
- **AND** 只读视图 SHALL 零段、零 manifest

## ADDED Requirements

### Requirement: 归档候选为除最新封段外全部

维护 SHALL 把除最新封段外、尚未写入 manifest 的全部封段搬入归档 [C8]，MUST NOT 以段时间、字节预算或年龄窗口筛选候选。搬迁的固定序（stage、manifest、rename、删热副本、收缩热索引）与崩溃收敛 SHALL 保持不变。

#### Scenario: 连续两次折叠后的热卷

- **WHEN** 默认部署（未声明归档）连续两次折叠并各自落 checkpoint
- **THEN** 最老的封段 SHALL 位于 `<path>.archive`，热卷只剩最新封段与开段

#### Scenario: 搬迁中断后重开

- **WHEN** 搬迁在 manifest 落盘后、删热副本前中断，随后重开
- **THEN** `convergeArchiveStructure` SHALL 按 manifest 完成剩余步骤，段与索引各一份，按身份读取三态不变
