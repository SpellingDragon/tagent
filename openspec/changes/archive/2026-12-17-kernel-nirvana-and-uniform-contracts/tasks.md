<!-- 只编排：本文件仅列域与收尾项；启动门：逻辑执行计划签字且首日红在档；波次=汇报分组，解锁=依赖入 main -->

```mermaid
graph TD
  W0["W0: 逻辑计划签字与首日红"] --> W1["W1: 01-debt-purge-and-hotreload-removal#01.101"]
  W1 --> W2["W2: 01-debt-purge-and-hotreload-removal#01.102"]
  W2 --> W3["W3: 02-uniform-core-contracts#02.201"]
  W3 --> W4["W4: 03-single-layer-factstore-and-search#03.301"]
  W4 --> W5["W5: 03-single-layer-factstore-and-search#03.302"]
  W5 --> W6["W6: 02-uniform-core-contracts#02.202"]
  W6 --> W7["W7: 04-isomorphic-agent-and-tools#04.401"]
  W7 --> W8["W8: 04-isomorphic-agent-and-tools#04.402, 05-core-and-feature-modules-reassembly#05.501, 05-core-and-feature-modules-reassembly#05.502, 05-core-and-feature-modules-reassembly#05.503"]
  W8 --> W9["W9: 06-thin-assembly-and-hosts-closure#06.601"]
  W9 --> W10["W10: 06-thin-assembly-and-hosts-closure#06.602"]
  W10 --> W11["W11: 06-thin-assembly-and-hosts-closure#06.603"]
  W11 --> WF["F1-F4 收尾门禁"]
```

- [x] 01 域 changes/01-debt-purge-and-hotreload-removal/：物理清除全部非 ADR 负债文档、5 条文档与形状棘轮门禁、1712 行伪契约索引注释、27 份生产内嵌 skeleton_assert 断言文件以及纵贯 5 域的 ADR-0007 运行期多代热更垂直柱（立 ADR-0008 与极简 README.md），将 runtime/state.Bindings 收敛为启动期静态不可变绑定 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-nirvana-and-uniform-contracts
- [x] 02 域 changes/02-uniform-core-contracts/：在 api/{durable,plugin,config,event} 与 runtime/checkpoint 确立四大统一度量衡正交契约：6 角色单层 FactStore、同构 PreHook/PostHook + 单一 Verdict 串联管线、ADR-0004 参数化 PluginMount/Module 注册表，以及零 fallbackSlices 豁免的 (consumer, scope) 显式空态有状态恢复协议 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-nirvana-and-uniform-contracts
- [x] 03 域 changes/03-single-layer-factstore-and-search/：物理删除 FileSegmentStore 与 kvOriginalStore 多键套娃及 3 个零调用死结构，落地每 Scope 单层帧日志 FactStore（完整承接 6 项生产角色、全目录树 fsync 与中部损坏零截断），并将 memory/replay 与 StoreSearcher 对齐至单次解码与扫描抗抖动有界向量缓存 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-nirvana-and-uniform-contracts
- [x] 04 域 changes/04-isomorphic-agent-and-tools/：将工具 PreHook[Call] 治理裁决与结果事实落盘内聚进 runtime/agent.Loop.dispatch 内核，消除主/子 Agent 分叉、子输入双重 After pass 与 Backflow 内存回退旁路；擦净重装全部 7 个 tool/*（保留 tool/spec），薄化 tool/subagent 并物理切断其对 features/rl 的反向导入 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-nirvana-and-uniform-contracts
- [x] 05 域 changes/05-core-and-feature-modules-reassembly/：将原特权核心消费者（delivery、compress、approval、query）与全部保留的 features/*（telemetry、governance、meditation、rl/sample 及 bench/*）改造为仅依赖公开四大标准契约（Module/PreHook/PostHook/StatefulConsumer/FactStore）的平权选装件，彻底消除空切片复活、宿主回调袋与 anchors.json 旁路文件 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-nirvana-and-uniform-contracts
- [x] 06 域 changes/06-thin-assembly-and-hosts-closure/：将 20,323 行的巨型 assembly 坍缩重装为仅执行静态配置解析、单层 FactStore 打开与统一 Module 注册表拼装的极薄组合根（物理移除 41 方法匿名接口、双写镜像、进程全局 skillLoads、fileFixer 内存回退与匿名嵌套塞装），对齐 cli、examples/{cli-host,wechat-bot}、集成测试与精简架构守卫，并在公共 Boot 入口完成涅槃重生全域闭环 —— 验证：bash scripts/validate.sh leaf status openspec/changes/kernel-nirvana-and-uniform-contracts
- [x] F1 基线外零改动：写面仅允许 .github, CHANGELOG.md, CONTRIBUTING.md, GLOSSARY.md, README.en.md, README.md, api, assembly, bench, cli, docs, examples, features, golden, internal, memory, openspec, runtime, scripts, tests, tool —— 验证：test -z "$(git diff --name-only HEAD -- . ':!.github' ':!CHANGELOG.md' ':!CONTRIBUTING.md' ':!GLOSSARY.md' ':!README.en.md' ':!README.md' ':!api' ':!assembly' ':!bench' ':!cli' ':!docs' ':!examples' ':!features' ':!golden' ':!internal' ':!memory' ':!openspec' ':!runtime' ':!scripts' ':!tests' ':!tool')"
- [x] F2 全量门禁：结构审查与见证校验全绿 —— 验证：bash scripts/validate.sh review openspec/changes/kernel-nirvana-and-uniform-contracts && bash scripts/validate.sh witness openspec/changes/kernel-nirvana-and-uniform-contracts
- [x] F3 DoD 逐条：直译锚转绿、承诺表与独立验证放行 —— 验证：bash scripts/validate.sh claims openspec/changes/kernel-nirvana-and-uniform-contracts f && bash scripts/validate.sh verify openspec/changes/kernel-nirvana-and-uniform-contracts f
- [x] F4 归档待裁：生成完成导览并停于法定停点待用户明示 —— 验证：bash scripts/validate.sh review openspec/changes/kernel-nirvana-and-uniform-contracts
