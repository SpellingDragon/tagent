## REMOVED Requirements

### Requirement: 热字节平台判据与超界观测 [C1]

**Reason**: 字节预算退役 [C1]。`hot_log_max_bytes`、`configured`、结构下限 `H`、`cutRequested` 与 `hot_over_budget` 一并删除；封段不再由字节比较触发。

**Migration**: 封段由含 checkpoint 事实的提交批触发，见本 delta 的 ADDED「封段随 checkpoint 批且热窗保留一代」。存量根首次 checkpoint 把既有历史封成一段，下一次 checkpoint 后搬走。

### Requirement: 配置门、结构下限与回退契约 [C6]

**Reason**: 预算键不存在后，“半声明即拒”的判据失去对象。

**Migration**: 配置门只拒显式 `archive_root` 与 `path` 规范化后同根，见本 delta 的 ADDED「配置门只拒归档根等于数据根」。

## ADDED Requirements

### Requirement: 封段随 checkpoint 批且热窗保留一代

提交批含 checkpoint 事实时，存储 SHALL 在该批 fsync 之后、返回之前封段，并在封段后立即执行维护 [C8]。实现 MUST NOT 以字节预算、超界观测或结构下限决定是否封段或是否维护。归档候选 SHALL 是除最新封段外、尚未写入 manifest 的全部封段。任一成功返回的 checkpoint 批之后，热卷 SHALL 只保留开段与最新一个封段；存量根的首次 checkpoint SHALL 把既有历史封成一个段，不要求分段迁移工具。

checkpoint 批在 active walk 使维护 pending 时 MUST NOT 返回 success [C16]；该批 `Commit` SHALL 返回 `ErrCommitUncertain`，保持已落值发布并标记维护 pending。pending 期间的后续普通 `Commit` SHALL 以具名 ledger sentinel `ErrArchiveMaintenancePending` 拒绝，MUST NOT 回答 `ErrCommitUncertain`（后者表示存储无法命名落盘结果；pending 是已知的可重试状态），装配 SHALL 按可重试失败落 failure-notice，MUST NOT 当作不确定结果终止回合。直到 walk 结束完成维护，后续 `Commit` 才可继续。维护失败 SHALL 拒后续工作，关闭重开 SHALL 按 manifest 收敛。实现 MUST NOT 新增维护延迟配置旋钮。

#### Scenario: 普通批不封段

- **WHEN** 提交批不含 checkpoint 事实
- **THEN** 存储 SHALL NOT 封段

#### Scenario: checkpoint 批封段并搬迁

- **WHEN** 热卷在一个封段加开段的状态下迎来又一条 checkpoint 批
- **THEN** 存储 SHALL 封出新段，并把上一个封段搬入归档，热卷只剩最新封段与开段（每个成功返回的 checkpoint 批之后热卷恒为一个封段加开段）

#### Scenario: 存量根整体封存

- **WHEN** 一个从未封段的大日志根迎来首次 checkpoint
- **THEN** 存储 SHALL 把既有历史封成一段；下一次 checkpoint 后该段在归档，热卷只剩一个封段与开段，最早键按身份仍可读

#### Scenario: 封段失败不冒成功

- **WHEN** checkpoint 批已 fsync 但封段失败
- **THEN** `Commit` SHALL 返回 `ErrCommitUncertain`，已发布的值保持可读

#### Scenario: active walk 维护未完成不得报 success

- **WHEN** checkpoint 批在 active walk 中封段，`maintainAfterCutLocked` 回答维护 deferred
- **THEN** `Commit` SHALL 返回 `ErrCommitUncertain`，MUST NOT 返回 nil
- **AND** 已发布值 SHALL 保持可读，后续 Commit SHALL 在维护完成前被拒绝
- **AND** walk 结束后 SHALL 完成维护，失败则关闭重开并按 manifest 收敛（`TestCheckpointCommitDoesNotReportSuccessWhileMaintenanceDeferred`）

#### Scenario: pending 期间的普通 Commit 具名拒绝

- **WHEN** 维护处于 pending，同一视图上再来一条不含 checkpoint 的普通提交批
- **THEN** `Commit` SHALL 返回 `ErrArchiveMaintenancePending`，既不返回 `ErrCommitUncertain` 也不返回 success
- **AND** 装配 SHALL 按可重试失败落 failure-notice（`TestCommitDuringPendingMaintenanceIsRejectedByName`）

### Requirement: 配置门只拒归档根等于数据根

写权开档时，ledger 单一 helper `ResolveArchiveRoot` SHALL 先对 path 与显式 `archive_root` 做 `filepath.Abs` 和 `filepath.Clean`，显式空值派生 `<clean path>.archive`；helper SHALL 由引擎唯一开点 `OpenAtomicStore` 调用（迁移与离线开 journal 的工具均经此），`OpenTier` 复用，只对持有归档面的 journal/localfile tier 生效；`MemoryPlanOf` 与直写 `OpenTier` SHALL 共用该 helper [C5]。显式值与 path 规范化后同根时，引擎开点与 `OpenTier` 两处 SHALL 均以 `ErrArchiveConfig` 拒绝 [C6]，不得复用 `ErrMemoryDeclaration`。`OpenTier` MUST NOT 要求任何预算键与归档根成对出现。`ErrMemoryDeclaration` SHALL 继续承载既有空声明、半 storage tier、agent 与顶层 tier 冲突、engine 冲突、engine 无 store 等 memory 声明错误，并承载声明 memory tier 的 agent 缺正数 `context_window`，MUST NOT 被收窄为只用于缺 `context_window`。

#### Scenario: 归档根等于数据根被拒

- **WHEN** storage tier 显式声明 `archive_root` 与 `path` 为同一目录
- **THEN** 引擎开点与直写 `OpenTier` SHALL 均以 `ErrArchiveConfig` 拒绝，不打开任何存储（`TestArchiveRootEqualToPathIsRefused`；`TestOpenTierRefusesArchiveRootEqualToPath`）

#### Scenario: 尾斜杠同根被拒

- **WHEN** `path` 为 `/data`，显式 `archive_root` 为 `/data/`，或存在等价的相对路径写法
- **THEN** 规范化后的同根判断 SHALL 成立，两处均返回 `ErrArchiveConfig`（`TestArchiveRootTrailingSlashEqualsPathIsRefused`）

#### Scenario: 无预算键照常开档

- **WHEN** storage tier 只声明 `type` 与 `path`
- **THEN** 引擎开点与 `OpenTier` SHALL 以同一 helper 派生的归档根开档，写权与归档面同时可用（`TestOpenTierDerivesArchiveRootByDefault`）

#### Scenario: 归档根只由引擎唯一开点派生

- **WHEN** 一次开档经引擎开点（装配启动的 `OpenAtomicStore`）、迁移工具 `migrate.go` 或离线开 journal 的 `scripts/fold-cold-root` 进入
- **THEN** 三者 SHALL 各自取同一 helper 的派生结果，MUST NOT 各自派生或两处比较
- **AND** 只写权 journal/localfile tier SHALL 得到归档面；不持有归档面的 tier MUST NOT 因该 helper 改变行为
