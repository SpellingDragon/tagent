# Proposal: 02-checkpoint-fence-and-approval-scope

## Why

M2: 检查点提交-快照原子写围栏、冷启动帧头优先恢复与审批单作用域闭合：闭合 runtime/checkpoint 在线事实提交折叠与快照切口的原子互斥围栏并实现先 HeadersOnly 读帧头、仅按需读尾部未快照业务正文的两阶段冷启动恢复；将 runtime/task/approval 持久化事实与检查点快照统一对齐至单作用域并支持前置治理待审标记幂等建单

## What Changes

- `02.201`：在 runtime/checkpoint.Consumer 建立提交折叠（Append+ApplyFact）与快照切口（CheckpointScope）的原子读写围栏（清理未接线死代码并修正伪断言注释），并将 RestoreScope 改造为先 HeadersOnly 扫帧头与读取 checkpoint 帧、仅对 Seq > minCutSeq 尾部业务帧读取正文重放的两阶段按需恢复
- `02.202`：将 ApprovalManager 具备完整会话地址的审批请求与 Decide 裁决事实统一落盘并快照于 durable.Session(addr) 单一作用域（仅无会话请求归 Framework），消除重启后旧会话快照覆盖新裁决的逆转复活缺陷，并在 PreCall 消费前置治理待审元数据幂等建单返回带 ref 的 VerdictHold

## 边界与依赖

- 依赖：01-factstore-and-search-purity#01.101
- 被依赖方：03-three-hooks-modules-and-zero-compat-config、04-isomorphic-agent-and-subagent-endpoint、05-zero-compat-assembly-and-host-closure
- 接口面：runtime/checkpoint.Consumer / Consumer.CheckpointScope / Consumer.RestoreScope / runtime/task/approval.ApprovalManager
- 禁止：禁止保留未接线的死锁 Fence 孤岛或失真注释、禁止 RestoreScope 无条件全扫已快照覆盖的历史大正文、禁止会话审批单跨 Framework 与 Session 双作用域分裂存储
