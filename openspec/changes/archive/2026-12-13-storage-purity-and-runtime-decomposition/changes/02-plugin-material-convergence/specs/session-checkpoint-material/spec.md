## ADDED Requirements

### Requirement: 插件实例契约单轨收敛至材料声明 [C5]

插件实例根接口 SHALL 仅由稳定名称与材料声明两项方法构成，管线装配与运行期分派 MUST 唯一读取实例声明的材料结构（读取端口、执行时机与失败策略），MUST NOT 保留端口兼容读法或默认回退推导。

#### Scenario: 实例接口不含旧端口方法且非法材料具名拒绝

- **WHEN** 检查 `plugin.Instance` 接口方法集并通过 `NewFlow` 装配全体内置与贡献插件或传入时机策略越界的材料声明
- **THEN** `plugin.Instance` 仅含 `Name` 与 `Material` 且全仓已挂载插件均无 `Port` 方法，非法材料声明被 `NewFlow` 具名拒绝（`TestInstanceContractConvergesOnSingleMaterialFace`、`TestNewFlowRefusesUndeclaredMaterialStrategies`、`TestAllMountedPluginsDeclareMaterialWithoutPortMethod`）
