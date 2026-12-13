<!-- 只编排：本文件仅列域与收尾项；启动门：逻辑执行计划签字且首日红在档；波次=汇报分组，解锁=依赖入 main -->

```mermaid
graph TD
  W0["W0: 逻辑计划签字与首日红"] --> W1["W1: 01-scoped-storage-and-lazy-boot#01.101, 02-plugin-material-convergence#02.201, 04-derived-vector-recall#04.401"]
  W1 --> W2["W2: 01-scoped-storage-and-lazy-boot#01.102, 02-plugin-material-convergence#02.202, 04-derived-vector-recall#04.402"]
  W2 --> W3["W3: 01-scoped-storage-and-lazy-boot#01.103, 03-tail-dynamic-context#03.301"]
  W3 --> W4["W4: 03-tail-dynamic-context#03.302"]
  W4 --> W5["W5: 03-tail-dynamic-context#03.303"]
  W5 --> W6["W6: 05-assembly-subsystem-extraction#05.501"]
  W6 --> W7["W7: 05-assembly-subsystem-extraction#05.502"]
  W7 --> W8["W8: 05-assembly-subsystem-extraction#05.503"]
  W8 --> W9["W9: 06-coherence-and-contract-sync#06.601"]
  W9 --> W10["W10: 06-coherence-and-contract-sync#06.602"]
  W10 --> WF["F1-F4 收尾门禁"]
```

- [x] 01 域 changes/01-scoped-storage-and-lazy-boot/：按 durable.Scope 隔离存储读写与热索引尾扫描、流式定点读历史且中间损坏零截断、冷启动按框架切点水位跳过静态休眠会话 WAL —— 验证：bash scripts/validate.sh leaf status openspec/changes/storage-purity-and-runtime-decomposition
- [x] 02 域 changes/02-plugin-material-convergence/：将 api/plugin.Instance 收口为 Name() + Material() 单一契约，删除全仓生产插件及范例中的冗余 Port() 兼容双轨 —— 验证：bash scripts/validate.sh leaf status openspec/changes/storage-purity-and-runtime-decomposition
- [x] 03 域 changes/03-tail-dynamic-context/：零兼容移除 environment_block 开关，将系统提示词、可见技能正文、可用插件清单、未结任务执行情况与 Pipeline.InjectEnvironment 统一迁入请求尾部常驻 RoleSystem —— 验证：bash scripts/validate.sh leaf status openspec/changes/storage-purity-and-runtime-decomposition
- [x] 04 域 changes/04-derived-vector-recall/：在 StoreSearcher 内建立以存活不可变事件引用和文本摘要为权威的纯内存派生向量缓存，消除重复查询全量重算并严守分区授权 —— 验证：bash scripts/validate.sh leaf status openspec/changes/storage-purity-and-runtime-decomposition
- [x] 05 域 changes/05-assembly-subsystem-extraction/：将压缩折叠、交付义务账本与检查点恢复三大领域引擎从 assembly/ 下沉至 memory/replay、runtime/compress、runtime/delivery 与 runtime/checkpoint，保持概念预算棘轮零抬升 —— 验证：bash scripts/validate.sh leaf status openspec/changes/storage-purity-and-runtime-decomposition
- [x] 06 域 changes/06-coherence-and-contract-sync/：刷新 Godoc API 快照与公开产品面基线、同步 EXTENSIONS/OPERATION/wiki 权威文档，并在公共宿主 Boot 入口完成五大问题域联合回归与全仓门禁验收 —— 验证：bash scripts/validate.sh leaf status openspec/changes/storage-purity-and-runtime-decomposition
- [x] F1 基线外零改动：写面仅允许 api, assembly, docs, examples, features, golden, memory, openspec, runtime, scripts, tests —— 验证：test -z "$(git diff --name-only HEAD -- . ':!api' ':!assembly' ':!docs' ':!examples' ':!features' ':!golden' ':!memory' ':!openspec' ':!runtime' ':!scripts' ':!tests')"
- [x] F2 全量门禁：结构审查与见证校验全绿 —— 验证：bash scripts/lint.sh && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh review openspec/changes/storage-purity-and-runtime-decomposition && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh witness openspec/changes/storage-purity-and-runtime-decomposition && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh comments openspec/changes/storage-purity-and-runtime-decomposition --root /Users/pengweiye/Documents/codes/tagent-recovery-archive
- [x] F3 DoD 逐条：直译锚转绿、承诺表与独立验证放行 —— 验证：bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh closure openspec/changes/storage-purity-and-runtime-decomposition && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh claims openspec/changes/storage-purity-and-runtime-decomposition f && bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning-8b6edcb4/scripts/validate.sh verify openspec/changes/storage-purity-and-runtime-decomposition f
- [x] F4 归档待裁：生成完成导览并停于法定停点待用户明示 —— 验证：bash scripts/gates/check-openspec.sh && python3 scripts/gates/check_spec_hygiene.py && python3 scripts/gates/check_doc_budget.py
