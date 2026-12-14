## ADDED Requirements

### Requirement: 单向分层零回边与薄组合根状态归位 [C1] [C2] [C3]

`memory/*` 包族 SHALL NOT 导入任何 `runtime/*`、`features/*` 或 `assembly` 包；`runtime/*` 包族 SHALL NOT 导入任何 `features/*` 或 `assembly` 包；压缩折叠、交付义务结算、检查点惰性恢复、代际发布面与 RL 租约的运行期可变状态 SHALL 由各自领域包宿主直接持有，`assembly.Run` 结构体字段总数 MUST NOT 超过既定组合根字段预算上限。

#### Scenario: 跨层反向导入清零与窄结构契约接线

- **WHEN** 审计全仓 Go 包导入边并经 `SeatGovernanceSlice` 挂载治理状态座
- **THEN** `memory/* -> runtime/*` 与 `runtime/* -> features/*` 导入边计数均为 0，且治理座绑定失败时具名返回错误（`TestLayerUnidirectionalityZeroReverseImports`、`TestSeatGovernanceSliceRefusesBindFailureCleanly`）

#### Scenario: 领域子系统自持运行现场且薄组合根字段受控

- **WHEN** 经 `Assemble` 启动运行实例并驱动压缩、交付、恢复与代际热重载
- **THEN** 三子系统直接维护自身运行现场而零依赖散装闭包群，`assembly.Run` 字段数 <=35 且非法重载不污染已发布代（`TestDomainSubsystemsOwnRuntimeStateWithoutClosureBags`、`TestThinCompositionRootRunStructStaysWithinFieldBudget`）
