# recovery-derivation-contract Specification

## Purpose

每个可恢复消费者只有一份状态派生，在线执行与重启恢复共用同一解释，任务/委派按 `Spec.Source` 归来源会话、通知与交付按 `Target` 归义务；切面覆盖由持有者自述，缺片不按空态启动；恢复前置关系由拥有者声明；时间戳、唤醒与观测留在 apply 之外。

## Requirements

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

### Requirement: 切面覆盖自述且缺片不按空态启动

每个 checkpoint 切片 SHALL 自述其覆盖的事实范围；框架 SHALL 按切片判定覆盖，MUST NOT 用投影或另一消费者的进度代替。无切片、切片缺失、切片损坏与新消费者首次接入 SHALL 分别具名处理；缺片 SHALL 读取该消费者所需历史或具名拒绝，MUST NOT 以空状态启动。

#### Scenario: 旧切面没有新消费者切片

- **WHEN** 最近 checkpoint 不含某已挂载消费者的切片
- **THEN** 该消费者 SHALL 从其所需历史重建或具名拒绝 boot
- **AND** 重启后其未决工作 SHALL 与原事实一致

#### Scenario: 切片损坏

- **WHEN** 切片载荷不可读
- **THEN** boot SHALL 具名拒绝，MUST NOT 静默按空状态继续

### Requirement: 恢复前置关系由拥有者声明

消费者之间的恢复顺序依赖 SHALL 由拥有者的装配关系或类型化声明表达；协调者 MUST NOT 解析具体消费者的业务载荷来决定顺序。确需先行的账户 SHALL 在切片恢复前完成初始化，并由至少一个正式入口场景验证。

#### Scenario: 邮箱依赖任务账户

- **WHEN** 恢复顺序要求任务账户先于欠账通知投递
- **THEN** 该依赖 SHALL 由装配关系表达并有正式入口证据
- **AND** 新增消费者 SHALL NOT 要求修改协调者的业务分支
