# Design: 02-checkpoint-fence-and-approval-scope

闭合 runtime/checkpoint 在线事实提交折叠与快照切口的原子互斥围栏并实现先 HeadersOnly 读帧头、仅按需读尾部未快照业务正文的两阶段冷启动恢复；将 runtime/task/approval 持久化事实与检查点快照统一对齐至单作用域并支持前置治理待审标记幂等建单

- `02.201` 触碰集：`runtime/checkpoint`
- `02.202` 触碰集：`runtime/task/approval`
