# checkpoint-fence-and-approval-scope：02-checkpoint-fence-and-approval-scope

#### Scenario: runtime/checkpoint 在线提交与快照切口原子写围栏及冷启动先帧头后尾部正文按需恢复 [C3]
- 当 多线程高并发交错执行事实提交折叠与 CheckpointScope 快照落盘后重启恢复，并对全部消费者已被最新检查点覆盖的休眠会话执行 RestoreScope
- 则 每个检查点的 CutSeq 与全体消费者快照状态 100% 原子对齐（零丢事实、零重复折叠、零跨消费者撕裂），且已覆盖休眠会话在冷启动期间对业务事实正文执行零磁盘读取

#### Scenario: ApprovalManager 会话单作用域事实/快照对齐防复活与前置治理待审标记幂等建单 [C4]
- 当 在会话写过含 pending 审批单的检查点后执行 Decide(denied/approved) 并直接崩溃重启，或前置 CallHook 在 CallPayload.Meta 注入待审意图流经 ApprovalManager.PreCall
- 则 会话审批请求与裁决事实统一落入同一 Session(addr) 作用域，重启后已拒绝或已批准请求绝不逆转复活回 pending，且前置待审意图在 PreCall 幂等生成可裁决审批单并返回携带真实 ref 的 VerdictHold
