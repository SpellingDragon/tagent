# Proposal: kernel-nirvana-and-uniform-contracts

## Why

以涅槃重生路线彻底消除历史叠床架屋负债：第一波物理剥离全部非 ADR 负债文档、5 条文档与形状棘轮锁链、1712 行伪契约注释、27 份生产内嵌 skeleton_assert.go 以及 ADR-0007 运行期多代热更垂直柱（立 ADR-0008 退回 ADR-0004 纯静态装配）；第二波将全仓碎片化接口统一度量衡为四大正交可组合原语契约（6 角色零有损单层 api/durable.FactStore、同构 PreHook/PostHook 与单一 Verdict 管线契约、零 fallbackSlices 豁免的 (consumer, scope) 统一有状态 Consumer 恢复协议、参数化 Module 注册表）；第三波剥除 memory/ledger 双层多键套娃与 runtime/agent 主子分叉（工具治理与落盘收归 Loop.dispatch 内核、切断 tool/subagent -> features/rl 反向依赖）；第四波按标准度量衡逐件干净重装 7 个 tool/*（含保留 tool/spec）、核心消费者（delivery/compress/approval/query）、可选特性（telemetry/governance/meditation/rl）、bench/*、极薄静态组合根 assembly 及 cli 与 examples 双宿主。

### 用户原话症状

- **S1**：「现在越叠越重，有点失控了。我们的核心应该是小而精美的，这个框架不是为了在一切场景下都能安然无恙，应当有所接受，也不及希望于能解决一切问题。只要遇上问题时，能保持充分的开放性就够了；007本身诞生时间也比较晚，可能没有充分理解项目设计就草率升级了」
- **S2**：「统一度量衡，现在的接口样式太多了，也不利于拓展和组合；所有的非核心职责都可以通过三个挂点拓展出来的特性，甚至核心职责也可以是」
- **S3**：「抛弃所有的非ADR文档，这些不是资产，可能是负债」
- **S4**：「用最激进的办法，先全部剥离保留核心，擦干净核心接口，再选着一件件重新装上；tool/spec 这个保留，作为agent可用工具；可以抛弃所有历史，我们涅槃重生」

### 必答一问

- 问：若全部 14 个叶任务与收尾门禁全绿完成，系统是否仍残留 ADR-0007 运行期多代热更状态机或非 ADR 负债文档与文档/形状棘轮锁链、核心接口是否仍分裂为多套裁决词汇与特权恢复切片（fallbackSlices / 空切片省略复活 / 41 方法匿名接口 / 双写镜像）、单层存储是否仍丢失 6 项生产角色或回退全扫历史正文、以及子 Agent 工具面（MCP/skill_load）是否仍可能绕过内核治理或反向依赖 features/rl？
- 答：不会——非 ADR 负债文档、5 条文档与形状棘轮门禁、1712 行伪契约注释、27 份生产 skeleton_assert.go 及 ADR-0007 多代热更垂直柱已物理清零并由 ADR-0008 锁定静态装配；核心契约统一收敛为四大正交度量衡（6 角色零有损单层 FactStore、同构 PreHook/PostHook 与单一 Verdict、零豁免 (consumer, scope) 显式空态 Consumer、参数化 Module 注册表）；Loop.dispatch 内核统一执行全工具面 FailClosed 治理与结果落盘且 tool/subagent 零依赖 features/rl；全量工作模块（含保留 tool/spec、delivery、compress、approval、telemetry、governance、meditation、rl、bench 与双示例宿主）均仅经公开标准契约平权选装组合，assembly 坍缩为极薄静态组合根并由 C1–C14 红转绿与变异击杀闭锁。

## What Changes

- **01-debt-purge-and-hotreload-removal**（M1: 非 ADR 负债文档/锁链门禁剥离与 ADR-0007 热更垂直柱拔除）：物理清除全部非 ADR 负债文档、5 条文档与形状棘轮门禁、1712 行伪契约索引注释、27 份生产内嵌 skeleton_assert 断言文件以及纵贯 5 域的 ADR-0007 运行期多代热更垂直柱（立 ADR-0008 与极简 README.md），将 runtime/state.Bindings 收敛为启动期静态不可变绑定
- **02-uniform-core-contracts**（M2: 擦干净核心接口——四大统一度量衡原语契约定义）：在 api/{durable,plugin,config,event} 与 runtime/checkpoint 确立四大统一度量衡正交契约：6 角色单层 FactStore、同构 PreHook/PostHook + 单一 Verdict 串联管线、ADR-0004 参数化 PluginMount/Module 注册表，以及零 fallbackSlices 豁免的 (consumer, scope) 显式空态有状态恢复协议
- **03-single-layer-factstore-and-search**（M3: 剥除双层存储套娃——6 角色零有损单层 FactStore 与抗抖动单次解码检索）：物理删除 FileSegmentStore 与 kvOriginalStore 多键套娃及 3 个零调用死结构，落地每 Scope 单层帧日志 FactStore（完整承接 6 项生产角色、全目录树 fsync 与中部损坏零截断），并将 memory/replay 与 StoreSearcher 对齐至单次解码与扫描抗抖动有界向量缓存
- **04-isomorphic-agent-and-tools**（M4: 内核回合循环真同构与 7 个工具包 tool/* 擦净重装（保留 tool/spec））：将工具 PreHook[Call] 治理裁决与结果事实落盘内聚进 runtime/agent.Loop.dispatch 内核，消除主/子 Agent 分叉、子输入双重 After pass 与 Backflow 内存回退旁路；擦净重装全部 7 个 tool/*（保留 tool/spec），薄化 tool/subagent 并物理切断其对 features/rl 的反向导入
- **05-core-and-feature-modules-reassembly**（M5: 核心消费者与可选特性按四大度量衡逐件平权选装）：将原特权核心消费者（delivery、compress、approval、query）与全部保留的 features/*（telemetry、governance、meditation、rl/sample 及 bench/*）改造为仅依赖公开四大标准契约（Module/PreHook/PostHook/StatefulConsumer/FactStore）的平权选装件，彻底消除空切片复活、宿主回调袋与 anchors.json 旁路文件
- **06-thin-assembly-and-hosts-closure**（M6: 极薄静态组合根 assembly 重装、全宿主示例对齐与全域涅槃联合闭环）：将 20,323 行的巨型 assembly 坍缩重装为仅执行静态配置解析、单层 FactStore 打开与统一 Module 注册表拼装的极薄组合根（物理移除 41 方法匿名接口、双写镜像、进程全局 skillLoads、fileFixer 内存回退与匿名嵌套塞装），对齐 cli、examples/{cli-host,wechat-bot}、集成测试与精简架构守卫，并在公共 Boot 入口完成涅槃重生全域闭环
