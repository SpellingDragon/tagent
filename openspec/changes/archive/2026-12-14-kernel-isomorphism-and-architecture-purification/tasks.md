<!-- 只编排：本文件仅列域与收尾项；启动门：逻辑执行计划签字且首日红在档；波次=汇报分组，解锁=依赖入 main -->

```mermaid
graph TD
  W0["W0: 逻辑计划签字与首日红"] --> W1["W1: 01-unidirectional-layers-and-state-ownership#01.101"]
  W1 --> W2["W2: 02-single-track-material-pipeline#02.201, 05-honest-durable-storage#05.501"]
  W2 --> W3["W3: 03-sublinear-query-and-bounded-search#03.301, 05-honest-durable-storage#05.502"]
  W3 --> W4["W4: 03-sublinear-query-and-bounded-search#03.302"]
  W4 --> W5["W5: 02-single-track-material-pipeline#02.202"]
  W5 --> W6["W6: 04-subagent-kernel-isomorphism#04.401"]
  W6 --> W7["W7: 04-subagent-kernel-isomorphism#04.402"]
  W7 --> W8["W8: 01-unidirectional-layers-and-state-ownership#01.102"]
  W8 --> W9["W9: 01-unidirectional-layers-and-state-ownership#01.103"]
  W9 --> W10["W10: 06-coherence-and-ratchet-closure#06.601"]
  W10 --> W11["W11: 06-coherence-and-ratchet-closure#06.602"]
  W11 --> WF["F1-F4 收尾门禁"]
```

- [x] 01 域 changes/01-unidirectional-layers-and-state-ownership/：切断 runtime/checkpoint->features 与 memory/query->runtime 两条反向依赖并将压缩、交付、检查点、代际重载与 RL 租约运行现场从 assembly.Run 归位至各自领域宿主，压降 assembly.Run 至 <=35 字段 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-isomorphism-and-architecture-purification
- [x] 02 域 changes/02-single-track-material-pipeline/：在 api/plugin.Pipeline 内激活 p.governors 消费并纳入 PortDeliveryRuling，令治理、交付裁决与遥测观测全量走 Instance.Material() 单轨管线，物理删除 WithPolicy/WithDeliveryRuler/WithObserver 及 ObservationSource/ObservationSink/Observer 旁路 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-isomorphism-and-architecture-purification
- [x] 03 域 changes/03-sublinear-query-and-bounded-search/：将 StoreSearcher 改为单遍扫描、锁外嵌入与有界 LRU 淘汰，并在 FileSegmentStore 建立纯内存派生摘要索引使 QueryEvents 下推过滤仅定点解码命中载荷 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-isomorphism-and-architecture-purification
- [x] 04 域 changes/04-subagent-kernel-isomorphism/：对齐 examples/cli-host 与 examples/wechat-bot 的 go.mod 至 v1.11.2-tagent.3，并拔除 tool/subagent 的 trpc runner 双轨使子 Agent 首次委派与续跑全量经 runtime/agent 同构内核执行 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-isomorphism-and-architecture-purification
- [x] 05 域 changes/05-honest-durable-storage/：在持久日志与会话日志的新建卷及原子替换路径补齐父目录 fsync 掉电持久化屏障，并物理移除单键 CLI 子进程版 rustviking_kv 及其残留引用 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-isomorphism-and-architecture-purification
- [x] 06 域 changes/06-coherence-and-ratchet-closure/：实质下调导出接口概念棘轮上限与测试钩子基线、刷新 Godoc 快照与权威文档，并在公共 assembly.Boot 入口完成五大纯化域联合回归及全仓门禁验收 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-isomorphism-and-architecture-purification
- [x] F1 基线外零改动：写面仅允许 api, assembly, cli, docs, examples, features, golden, memory, openspec, runtime, scripts, tests, tool —— 验证：test -z "$(git diff --name-only HEAD -- . ':!api' ':!assembly' ':!cli' ':!docs' ':!examples' ':!features' ':!golden' ':!memory' ':!openspec' ':!runtime' ':!scripts' ':!tests' ':!tool')"
- [x] F2 全量门禁：结构审查与见证校验全绿 —— 验证：bash scripts/lint.sh && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh review openspec/changes/kernel-isomorphism-and-architecture-purification && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh witness openspec/changes/kernel-isomorphism-and-architecture-purification && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh comments openspec/changes/kernel-isomorphism-and-architecture-purification --root /Users/pengweiye/Documents/codes/tagent-recovery-archive
- [x] F3 DoD 逐条：直译锚转绿、承诺表与独立验证放行 —— 验证：bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh closure openspec/changes/kernel-isomorphism-and-architecture-purification && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh claims openspec/changes/kernel-isomorphism-and-architecture-purification f && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh verify openspec/changes/kernel-isomorphism-and-architecture-purification f
- [x] F4 归档待裁：生成完成导览并停于法定停点待用户明示 —— 验证：bash scripts/gates/check-openspec.sh && python3 scripts/gates/check_spec_hygiene.py && python3 scripts/gates/check_doc_budget.py
