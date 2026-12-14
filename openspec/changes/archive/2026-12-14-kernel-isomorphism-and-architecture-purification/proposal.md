# Proposal: kernel-isomorphism-and-architecture-purification

## Why

在基线 586d3d67 之上彻底完成五大架构纯化与最后一公里收口：切断 memory/* 对 runtime/* 与 runtime/* 对 features/* 的反向依赖并将组合根 assembly.Run 的领域状态所有权归位下沉（S1）、将 Governor/DeliveryRuler/事后观测彻底单轨收敛至 api/plugin.Instance.Material() 并物理删除旁路接口（S2）、建立 FileSegmentStore 纯派生摘要索引下推亚线性 QueryEvents 并将 StoreSearcher 改为单遍扫描加锁外嵌入与有界 LRU（S3）、拔除 tool/subagent 的 trpc-agent-go/runner 双轨使主子 Agent 同构运行于 runtime/agent 回合内核并对齐全仓 3 份 go.mod 至 v1.11.2-tagent.3（S4）、补齐持久化日志建卷与原子 Rename 的父目录 fsync 掉电屏障并零兼容移除单键 CLI 子进程版 rustviking_kv（S5；依 S1 追问卡 2 裁定，同会话在途模型流中途抢占显式留作独立演进项，绝不静默收窄），最后压降概念预算与公开产品面棘轮并同步权威契约文档。

### 用户原话症状

- **S1**：「assembly/run.go 仍持有约 95 个状态字段与多把锁且 runtime/{compress,delivery,checkpoint} 依赖散装闭包回调反向读写 assembly.Run；同时 memory/query 反向依赖 runtime/state 与 runtime/task，runtime/checkpoint/slices.go 反向依赖 features/evolution/governance」
- **S2**：「api/plugin/phases.go 装配了 p.governors 却未在管线内消费（走 WithPolicy 旁路），DeliveryRuler 游离在 Material 端口闭表外（走 WithDeliveryRuler 旁路），observe.go 残留零消费 ObservationSource 及与 PostCommitObserver 平行重复的 ObservationSink/Observer 旁路」
- **S3**：「assembly/read.go 的 tierQuerySource.QueryEvents 每次全量遍历并 JSON 解码目标分区全部事件；memory/search/store_searcher.go 单次检索双遍扫描分区且 vectors 派生缓存无容量上限与 LRU 淘汰」
- **S4**：「子 Agent 在 tool/subagent/builder.go 直接运行 trpc-agent-go/runner.NewRunner 双轨路径而未与主 Agent 的 runtime/agent 回合内核（尾部动态上下文、ToolOrder、单轨插件管线）同构；且 examples/cli-host 与 examples/wechat-bot 的 go.mod 滞留旧版未对齐主仓 v1.11.2-tagent.3」
- **S5**：「journal.go 与 session_journal.go 在建卷与原子 os.Rename 后缺少父目录 fsync 掉电持久化屏障，且 memory/ledger/rustviking_kv.go 每次读写起单键 CLI 子进程并拒绝多键原子批写；同会话在途模型流中途抢占按裁定单独立项并在边界显式登记」

### 必答一问

- 问：若全部 13 个叶任务与收尾门禁全绿归档，组合根 assembly.Run 是否仍会堆叠领域运行现场或残留 memory/*->runtime/* 与 runtime/*->features/* 反向依赖、插件是否仍存在游离于 Instance.Material() 之外的治理/交付/观测旁路、历史查询与向量检索是否仍会全分区盲目解码或无界膨胀、子 Agent 是否仍会回退至 trpc runner 双轨或出现宿主 go.mod 漂移、以及持久底座是否仍会漏刷父目录 fsync 或残留非原子单键 CLI 存储桥？
- 答：不会——memory/query 迁入 runtime/query 且 runtime/checkpoint 以窄结构契约解耦后反向依赖归零、三大运行时子系统与代际/租约宿主直接持有领域运行现场使 assembly.Run 字段压降至 <=35；Governor/DeliveryRuler/观测全量经 Instance.Material() 单轨入流且旁路接口物理清零；QueryEvents 凭内存派生摘要索引亚线性定点解码且 StoreSearcher 单遍扫描并以有界 LRU 淘汰；tool/subagent 零引用 trpc runner 并与主 Agent 同构复用 runtime/agent 尾部动态上下文与插件管线且 3 份 go.mod 统一锁定 v1.11.2-tagent.3；journal 与 session_journal 全部建卷及 Rename 均配对父目录 fsync 且单键 CLI 版 rustviking_kv 物理移除（同会话在途模型流抢占已按追问卡 2 显式单独立项），并由 C1–C13 红转绿与变异击杀及概念棘轮下调共同闭锁。

## What Changes

- **01-unidirectional-layers-and-state-ownership**（M1: 单向分层闭锁与组合根领域状态所有权下沉）：切断 runtime/checkpoint->features 与 memory/query->runtime 两条反向依赖并将压缩、交付、检查点、代际重载与 RL 租约运行现场从 assembly.Run 归位至各自领域宿主，压降 assembly.Run 至 <=35 字段
- **02-single-track-material-pipeline**（M2: 插件管线彻底单轨化至 Instance.Material()）：在 api/plugin.Pipeline 内激活 p.governors 消费并纳入 PortDeliveryRuling，令治理、交付裁决与遥测观测全量走 Instance.Material() 单轨管线，物理删除 WithPolicy/WithDeliveryRuler/WithObserver 及 ObservationSource/ObservationSink/Observer 旁路
- **03-sublinear-query-and-bounded-search**（M3: 分区事件亚线性查询与 StoreSearcher 单遍有界 LRU）：将 StoreSearcher 改为单遍扫描、锁外嵌入与有界 LRU 淘汰，并在 FileSegmentStore 建立纯内存派生摘要索引使 QueryEvents 下推过滤仅定点解码命中载荷
- **04-subagent-kernel-isomorphism**（M4: 主子 Agent 执行内核同构与全仓 go.mod 对齐）：对齐 examples/cli-host 与 examples/wechat-bot 的 go.mod 至 v1.11.2-tagent.3，并拔除 tool/subagent 的 trpc runner 双轨使子 Agent 首次委派与续跑全量经 runtime/agent 同构内核执行
- **05-honest-durable-storage**（M5: 持久存储掉电目录 fsync 屏障与伪生产单键桥清理）：在持久日志与会话日志的新建卷及原子替换路径补齐父目录 fsync 掉电持久化屏障，并物理移除单键 CLI 子进程版 rustviking_kv 及其残留引用
- **06-coherence-and-ratchet-closure**（M6: 概念与产品面棘轮净降、权威文档同步及五大纯化域端到端闭环）：实质下调导出接口概念棘轮上限与测试钩子基线、刷新 Godoc 快照与权威文档，并在公共 assembly.Boot 入口完成五大纯化域联合回归及全仓门禁验收
