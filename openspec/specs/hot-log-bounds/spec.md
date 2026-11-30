# hot-log-bounds Specification

> 01 域现行验收契约。承诺 id、条件句与量名以本文件为准；[contracts/archive.md](../../changes/archive/2026-11-25-bounded-hot-log/changes/01-bounds-contract/contracts/archive.md) 是冻结的历史验收证据，不反向定义现行行为。判据修订 SHALL 先改本文件与 01.102 证据，02/03 域的规格只引用不复述。

## Purpose

热日志有界化的判据面：增长构成先实测且正文单份；封段只随含 checkpoint 事实的提交批，热窗恒为开段加最新封段，归档候选是除最新封段外的全部封段，无字节、年龄或代数旋钮；归档根由 ledger 单一 helper 派生，配置门只拒归档根等于数据根；维护未完成时该批不得报 success。四类成本读数分离且开档不预扫归档卷。本文件是封段与归档判据的现行事实源。

## Requirements

### Requirement: 增长构成先实测，正文单份

任何有界机制 SHALL 以实测的增长构成为依据：按 journal 帧内键族记录字节占比（事件、window 元、正文族、引用族、`checkpoint:` 切片、`quiet:` 标记、派生索引），并给出每个量的可复跑测量定义。判据中的每个量 MUST NOT 用单点读数或未归因残差充当界。

一条事实的正文 SHALL 只有一份权威副本：事实提交 MUST NOT 在事件体之外再造一份正文副本；新根提交后，journal 内 MUST NOT 出现与事件体重复的正文键。读面在引用旁没有正文副本时 SHALL 经事实身份读取事件体，并按引用的摘要与长度对落盘字节复算，复算不符 SHALL 具名拒绝（`ErrIntegrityMismatch`），MUST NOT 返回空、截短或「不存在」。旧构建写出的根（引用旁带正文副本）SHALL 保持只读兼容，读面逐字节不变，MUST NOT 为其补造第二份副本。归档单位 SHALL 是整帧含事件体，MUST NOT 另带正文副本。

#### Scenario: 正文双份先单一化

- **WHEN** 实测发现同一正文存于事件体与正文键两处
- **THEN** 计划 SHALL 先立单一化项，再定归档单位
- **AND** 归档设计 MUST NOT 把两份带进去

#### Scenario: 新根只留单份正文

- **WHEN** 新根提交一条带正文的事实
- **THEN** journal 内 SHALL 无正文键副本，且按身份读与召回读回字节与提交正文全等（`TestFreshRootStagesNoBlobCopy`、`TestRecallReadsTheEventBodyWhenNoBlobIsStaged`）
- **AND** 同身份异字节重试 SHALL 具名拒绝，MUST NOT 覆盖既有引用

#### Scenario: 旧根只读兼容

- **WHEN** 旧构建写出的根在引用旁带正文副本
- **THEN** 读面 SHALL 命中并逐字节全等（`TestOldBlobRootReadsUnchanged`）
- **AND** 读面 MUST NOT 清理或改写旧副本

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

### Requirement: 成本读数分离与开档口径 [C4]

验收 SHALL 分列四类读数，MUST NOT 以任一类替代另一类：热卷字节（平台判据）、归档卷字节（随历史增长，显式声明）、跨档定位读延迟、开档恢复成本（完整性校验字节与索引重建量）。MUST NOT 把归档增长说成热卷达标；MUST NOT 以单代或单点读数宣布平台收敛。

声明 `archive_root` 的部署，开档 SHALL NOT 全量预扫归档卷：稳态归档段 SHALL 读时校验；崩溃残留仍有已陈述热副本或待收缩 journal 前缀时，删除最后良好副本前 SHALL 对对应本代段／索引补验摘要。开档完整性校验与索引重建 SHALL 有界于热窗；MUST NOT 以段头自述摘要替代实算，也 MUST NOT 扫描既有归档代。未声明 `archive_root` 的视图仍按「配置门只拒归档根等于数据根」校验整条开日志，不适用本有界口径。

#### Scenario: 验收口径分离

- **WHEN** 汇报有界达成
- **THEN** 热卷平台读数与归档增长读数 SHALL 同时在场
- **AND** 跨档读延迟与开档恢复成本 SHALL 单列

#### Scenario: 开档不预扫归档

- **WHEN** 归档卷字节随代增长而开档
- **THEN** 开档校验字节 SHALL 有界于热窗，MUST NOT 随归档卷增长
- **AND** 稳态归档段在校验失败时 SHALL 在读时具名拒绝；崩溃残留删除最后热副本前 SHALL 只对对应本代段／索引补验摘要，MUST NOT 于开档期扫既有归档代
