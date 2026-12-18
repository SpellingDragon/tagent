<!-- 只编排：本文件仅列域与收尾项；启动门：逻辑执行计划签字且首日红在档；波次=汇报分组，解锁=依赖入 main -->

```mermaid
graph TD
  W0["W0: 逻辑计划签字与首日红"] --> W1["W1: 01-factstore-and-search-purity#01.101"]
  W1 --> W2["W2: 01-factstore-and-search-purity#01.102, 02-checkpoint-fence-and-approval-scope#02.201, 02-checkpoint-fence-and-approval-scope#02.202"]
  W2 --> W3["W3: 04-isomorphic-agent-and-subagent-endpoint#04.401"]
  W3 --> W4["W4: 04-isomorphic-agent-and-subagent-endpoint#04.402"]
  W4 --> W5["W5: 03-three-hooks-modules-and-zero-compat-config#03.301"]
  W5 --> W6["W6: 03-three-hooks-modules-and-zero-compat-config#03.302"]
  W6 --> W7["W7: 05-zero-compat-assembly-and-host-closure#05.501"]
  W7 --> W8["W8: 05-zero-compat-assembly-and-host-closure#05.502"]
  W8 --> WF["F1-F4 收尾门禁"]
```

- [x] 01 域 changes/01-factstore-and-search-purity/：封闭 memory/ledger 在 history.log 静默尾截断、active.log 中部帧长越界截断与 ReadSlice 裸读无校验上的持久契约缺口并为冷休眠 Scope 索引设界；修复 memory/search 向量缓存 protected 段永久僵死、深翻页单腿硬截断及分页/重放预算整数溢出 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-feature-endpoint-closure
- [x] 02 域 changes/02-checkpoint-fence-and-approval-scope/：闭合 runtime/checkpoint 在线事实提交折叠与快照切口的原子互斥围栏并实现先 HeadersOnly 读帧头、仅按需读尾部未快照业务正文的两阶段冷启动恢复；将 runtime/task/approval 持久化事实与检查点快照统一对齐至单作用域并支持前置治理待审标记幂等建单 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-feature-endpoint-closure
- [x] 03 域 changes/03-three-hooks-modules-and-zero-compat-config/：在 api/plugin 增设轻量可选模块诊断与运行时宿主回调端口；打通 governance action: hold 与 approval 的协同建单（无审批器时 fail-closed）；在 meditation.Module 内闭环驱动 Reflection 循环并将放电/水位推进落为链上可重放事实；使 rl.Module 完全经三挂点自包含采集轨迹并自报诊断 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-feature-endpoint-closure
- [x] 04 域 changes/04-isomorphic-agent-and-subagent-endpoint/：修复 runtime/agent.Loop 在动态/声明式子 Agent 上的 Flow 治理继承、全事实单次规范事件体 FactObserver 观测、尾部动态 RoleSystem 组装、Loop.observed 有界窗口与有界停机排空；物理剪除 tool/subagent 中未接线的多轮 continuation 续接表与独立 capture 封口孤岛，并修复 assembly 工具装配对声明式子 Agent exec/mcp_* 工具的静默剥离与提示词吞错 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-feature-endpoint-closure
- [x] 05 域 changes/05-zero-compat-assembly-and-host-closure/：清零 api/config 与 assembly 旧特性专属配置节兼容糖、Loop.SetCapture 内核录制专口、组合根具体插件指针强转及 DiagnosticReport 特性专属槽位；收口 Run.Close 真排空、同步任务通知回流、SetDeliveryPending 接线与全活跃作用域检查点；将 golden/runtime 守卫表例外全部清零并迁移 examples/wechat-bot 双 YAML 与架构文档至终态 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-feature-endpoint-closure
- [x] F1 基线外零改动：写面仅允许 README.md, api, assembly, cli, docs, examples, features, golden, memory, openspec, runtime, scripts, tests, tool —— 验证：test -z "$(git diff --name-only HEAD -- . ':!README.md' ':!api' ':!assembly' ':!cli' ':!docs' ':!examples' ':!features' ':!golden' ':!memory' ':!openspec' ':!runtime' ':!scripts' ':!tests' ':!tool')"
- [x] F2 全量门禁：结构审查与见证校验全绿 —— 验证：bash scripts/validate.sh review openspec/changes/kernel-feature-endpoint-closure && bash scripts/validate.sh witness openspec/changes/kernel-feature-endpoint-closure
- [x] F3 DoD 逐条：直译锚转绿、承诺表与独立验证放行 —— 验证：bash scripts/validate.sh claims openspec/changes/kernel-feature-endpoint-closure f && bash scripts/validate.sh verify openspec/changes/kernel-feature-endpoint-closure f
- [ ] F4 归档待裁：生成完成导览并停于法定停点待用户明示 —— 验证：bash scripts/validate.sh review openspec/changes/kernel-feature-endpoint-closure
