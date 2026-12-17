# 审核包络 r1（kernel-nirvana-and-uniform-contracts S5 规划收口独立语义审查，由 Ω 冻结）

- changed: openspec/changes/kernel-nirvana-and-uniform-contracts/plan.json 及单向编译派生的 44 份多级规格文档与首日直译症状总锚 assembly/nirvana_coherence_anchor_test.go
- invariants:
  - a 用户原话 S1-S4（抛弃全部非 ADR 文档负债、废止草率升级的 ADR-0007 退回 ADR-0004 静态装配、统一度量衡四大正交契约、先剥离擦净底座再平权选装重装、保留 tool/spec 作为 Agent 可用工具、主仓 main 原地推进）逐条有明确承载叶且零静默裁剪
  - b 四大统一度量衡契约（6 角色零有损单层 api/durable.FactStore、同构 PreHook/PostHook 与唯一 Verdict 枚举、零 fallbackSlices 豁免的 (consumer, scope) 显式空态 StatefulConsumer、参数化 PluginMount/Module 注册表）正交覆盖全部核心职责与可选特性并根除 41 方法匿名接口与双写镜像
  - c 删减历史结构零不可逆能力有损：单层 FactStore 完整兑现排他目录写锁、O(1) 同键幂等与异文冲突判定、ReadSlice 字节直读、Scope 头过滤零休眠白读、全目录树 fsync 与中部损坏零截断 ErrArchiveCorrupt
  - d 主子 Agent 全工具面（常规工具、MCP、skill_load）治理与结果落盘收归 runtime/agent.Loop.dispatch 内核，物理切断 tool/subagent -> features/rl 反向导入并消除进程全局 skillLoads 串扰
  - e C1-C14 承诺与 6 域 14 叶三锚闭合，首日直译症状总锚 assembly/nirvana_coherence_anchor_test.go 不含被测模块 mock、仅调用跨波次稳定公开 API、在基线 main@522bf625 真实运行必红（acceptance/red/C14.txt 在档）且非测试生产源码保持零改动
- exclusions: S6 各叶生产代码改写、各叶实现期变异补丁 acceptance/mutations/C1.patch..C14.patch 与归档转正 F4
- probe-budget: 5 类只读规划与源码对齐探针（原话与 ADR 0002-0006 对齐、单层存储 6 角色无损核对、四大统一度量衡与三挂点映射、波次写面与架构精化边/符号闭合、首日症状锚真实必红与零生产改动核验）
- stop: 不变量 a-e 全部附带实证凭据与机判 exit 0 记录，frontier 为空
