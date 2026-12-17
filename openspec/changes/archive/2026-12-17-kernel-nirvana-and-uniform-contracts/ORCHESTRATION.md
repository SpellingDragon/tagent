# ORCHESTRATION: kernel-nirvana-and-uniform-contracts

## 一、结论

以涅槃重生路线彻底消除历史叠床架屋负债：第一波物理剥离全部非 ADR 负债文档、5 条文档与形状棘轮锁链、1712 行伪契约注释、27 份生产内嵌 skeleton_assert.go 以及 ADR-0007 运行期多代热更垂直柱（立 ADR-0008 退回 ADR-0004 纯静态装配）；第二波将全仓碎片化接口统一度量衡为四大正交可组合原语契约（6 角色零有损单层 api/durable.FactStore、同构 PreHook/PostHook 与单一 Verdict 管线契约、零 fallbackSlices 豁免的 (consumer, scope) 统一有状态 Consumer 恢复协议、参数化 Module 注册表）；第三波剥除 memory/ledger 双层多键套娃与 runtime/agent 主子分叉（工具治理与落盘收归 Loop.dispatch 内核、切断 tool/subagent -> features/rl 反向依赖）；第四波按标准度量衡逐件干净重装 7 个 tool/*（含保留 tool/spec）、核心消费者（delivery/compress/approval/query）、可选特性（telemetry/governance/meditation/rl）、bench/*、极薄静态组合根 assembly 及 cli 与 examples 双宿主。；全流程经签字快照锁与无状态喂食器驱动：W1(01-debt-purge-and-hotreload-removal#01.101)；W2(01-debt-purge-and-hotreload-removal#01.102)；W3(02-uniform-core-contracts#02.201)；W4(03-single-layer-factstore-and-search#03.301)；W5(03-single-layer-factstore-and-search#03.302)；W6(02-uniform-core-contracts#02.202)；W7(04-isomorphic-agent-and-tools#04.401)；W8(04-isomorphic-agent-and-tools#04.402, 05-core-and-feature-modules-reassembly#05.501, 05-core-and-feature-modules-reassembly#05.502, 05-core-and-feature-modules-reassembly#05.503)；W9(06-thin-assembly-and-hosts-closure#06.601)；W10(06-thin-assembly-and-hosts-closure#06.602)；W11(06-thin-assembly-and-hosts-closure#06.603)。

## 二、编排四问

- **次序**：W1(01-debt-purge-and-hotreload-removal#01.101)；W2(01-debt-purge-and-hotreload-removal#01.102)；W3(02-uniform-core-contracts#02.201)；W4(03-single-layer-factstore-and-search#03.301)；W5(03-single-layer-factstore-and-search#03.302)；W6(02-uniform-core-contracts#02.202)；W7(04-isomorphic-agent-and-tools#04.401)；W8(04-isomorphic-agent-and-tools#04.402, 05-core-and-feature-modules-reassembly#05.501, 05-core-and-feature-modules-reassembly#05.502, 05-core-and-feature-modules-reassembly#05.503)；W9(06-thin-assembly-and-hosts-closure#06.601)；W10(06-thin-assembly-and-hosts-closure#06.602)；W11(06-thin-assembly-and-hosts-closure#06.603)，按前置满足与 `touches` 连通分量合单并发派发。
- **授权**：每单严格限制于叶 `touches` 白名单，禁止触犯 `forbidden_edges`。
- **凭据**：一律经 `osmp done` / `leaf done` 凭运行器事件写入 `acceptance/ledger.tsv`。
- **释放**：任一工单落账后运行 `osmp step` 纯函数重算就绪集当场续派。

## 三、明细

详见 [design.md](design.md)（D1–D5）与 `LOGICAL_PLAN.html` 四视图。

## 四、台账

- 编译初始化：从唯一计划真源 `kernel-nirvana-and-uniform-contracts` 单向生成物理 OpenSpec 产物。
