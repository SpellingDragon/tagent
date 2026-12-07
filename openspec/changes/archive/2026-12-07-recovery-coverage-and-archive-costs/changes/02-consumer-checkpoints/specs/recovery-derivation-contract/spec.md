## MODIFIED Requirements

### Requirement: 每个可恢复消费者只有一份状态派生 [C5]

每个可恢复消费者 SHALL 以一个有类型状态应用规则解释其事实；在线提交与恢复 SHALL 使用同一规则。`Spec.Source` 决定任务/委派的会话归属，通知与交付的 `Target` 决定其义务归属。恢复仅重建状态，不得直接触发对外动作；进程内时间不计入状态等价比较。

#### Scenario: 来源会话与通知去向不混淆

- **WHEN** 一个任务从 A 受理并将通知交付给 B
- **THEN** 任务管理方的恢复记录 SHALL 归 A 的来源会话，通知义务按既定 `Target` 规则恢复
- **AND** 不得把 B 的文件当作 A 的任务登记副本（`TestTasksRestoreFromTheirSourceSession`）

#### Scenario: 恢复阶段不产生新外部动作

- **WHEN** 从会话切片恢复任务、输入和交付
- **THEN** 切片恢复期间不得调用工具、发送或折叠
- **AND** 恢复完成后各拥有者再推进义务（`TestRecoveryCompletesBeforeDeliveryRetries`）
