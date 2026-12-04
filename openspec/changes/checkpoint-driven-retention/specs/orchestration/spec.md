## ADDED Requirements

### Requirement: 三域派发与依赖门

一级 SHALL 只编排本变更的三个域（配置面、checkpoint 与热窗、门禁与规格），并以各域 `tasks.md` 的叶级前置为解锁条件。W0 SHALL 是症状锚叶重红；配置基础叶 SHALL 在重红取得行为失败证据后派发。W1 SHALL 只含配置基础叶。W2 SHALL 按“预算门 → binding 刷新 → 长上下文熔断 → 折叠链 → checkpoint”串行：binding 刷新 SHALL 依赖配置基础与预算门删除，折叠链 SHALL 依赖配置基础与熔断叶；共享 `runtime/agent` 写面的叶 SHALL NOT 并发；其余波次与前置 SHALL 与一级 design D3、tasks Mermaid 和 ORCHESTRATION 台账一致。

#### Scenario: 三个域各承一段契约

- **WHEN** 核对一级编排的域划界
- **THEN** 域目录 SHALL 恰为 `01-config-surface`、`02-checkpoint-retention`、`03-gates-and-specs`
- **AND** 一级 SHALL NOT 越域承载上述三域的产品 Requirement

#### Scenario: 重红未完成不解锁配置叶

- **WHEN** 症状锚叶尚未在当前候选上重跑并取得行为红证据
- **THEN** 配置基础叶 SHALL NOT 派发
- **AND** 依赖手工 checkpoint 的旧日志 SHALL NOT 作为自动接线证据

#### Scenario: binding 刷新叶等待预算门删除

- **WHEN** 预算门叶尚未通过
- **THEN** binding 刷新叶 SHALL NOT 派发
- **AND** 其前置 SHALL 记录为配置基础与预算门叶

#### Scenario: 折叠链叶等待熔断叶

- **WHEN** 长上下文熔断叶尚未通过
- **THEN** 折叠链叶 SHALL NOT 派发
- **AND** 其前置 SHALL 记录为配置基础与熔断叶，binding 刷新叶只经串行次序传递

### Requirement: 单一派发入口与触碰集门

`ORCHESTRATION.md` SHALL 是唯一派发契约；叶实施 SHALL 不超出其触碰集。跨叶共享文件 SHALL 由锁表串行，验证命令 SHALL 独立记录 exit，build/test SHALL NOT 与 commit 串联。产品合同 SHALL 只存在于域 spec；一级 orchestration SHALL NOT 重复单一容量、运行期 checkpoint、binding 刷新、热窗归档或门禁减法的产品 Requirement。

#### Scenario: 越域触碰被拒

- **WHEN** 某叶需要修改 ORCHESTRATION 触碰集之外的产品代码、测试、脚本、golden、主 spec 或冻结归档
- **THEN** 实施 SHALL 停止并上报，SHALL NOT 自行扩大白名单

#### Scenario: 产品合同无第二权威

- **WHEN** 审查一级 `specs/orchestration/spec.md`
- **THEN** 该文件 SHALL 只含编排、依赖、合并与放行要求
- **AND** 产品行为 SHALL 由对应域 spec 单独承载

#### Scenario: 预置锚不重复定义

- **WHEN** 工作树已存在某叶的测试锚而基线中不存在
- **THEN** 该锚 SHALL 登记在 ORCHESTRATION 台账的预置锚表（文件、归属叶、当前红因），其文件 SHALL 列入该叶触碰集
- **AND** 该叶的任务行 SHALL 标注“已预置”并只转绿，SHALL NOT 写为“新增”或“既有回归”；基线与工作树均不存在的锚 SHALL 标注“新增”

### Requirement: 合并与规格转正

一级 delta SHALL 由 `openspec archive` 同步；域级 delta SHALL 人工原字节搬运到主 spec，MUST NOT 把 `## ADDED/MODIFIED Requirements` 直接写进主 spec。REMOVED SHALL 指向已转正主 spec 的既有 Requirement；冻结归档与历史审报告 SHALL NOT 改写，现行主 spec 的 Requirement 可经 MODIFIED/REMOVED delta 修改，勘误只用于不改正文的补充。F 勾选 SHALL 先于 archive，归档目录 SHALL 保持冻结。

#### Scenario: 域级 delta 转正

- **WHEN** 三域实施完成并准备归档
- **THEN** 每个域 Requirement SHALL 按其 delta 类型转正到唯一能力主 spec
- **AND** 主 spec SHALL 保留 `## Purpose` 与 `## Requirements`，不得出现 delta 小节

#### Scenario: 历史勘误不改写

- **WHEN** 现行合同与历史 Requirement 冲突
- **THEN** 新变更 SHALL 以 MODIFIED/REMOVED 或独立勘误段处理
- **AND** 冻结归档与历史审报告的 body SHALL 保持原字节；现行主 spec 经 MODIFIED/REMOVED delta 修改

### Requirement: 不提交基线与独立审放行

本轮 SHALL NOT 提交或推送。代码契约 diff SHALL 以 `ab894c51` 为基线；四主规格与 `doc_budget.json` SHALL 以 `acceptance/baseline/` 快照为基线，前置转正 MUST NOT 计成本次漂移。

历史轮次的阻断项及报告 SHALL 原样保留；主线程复核 SHALL 明确标注为非独立审且不得作为放行凭据。独立审 SHALL 可随 S5 修复迭代，每轮 SHALL 只读审查当前规划与证据。只有末轮 frontier 为空且 verdict 为“放行”才可进入 F，F SHALL 只认末轮。历史审报告 MUST 保留在 `acceptance/verification/history/`，不得作为追加轮次或当前放行凭据。当前轮次、verdict 与下一步 SHALL 只记在 ORCHESTRATION 台账，MUST NOT 写入本规格或设计。

#### Scenario: 前置转正不计漂移

- **WHEN** F1 对账四主规格与 `doc_budget.json`
- **THEN** diff SHALL 只含本次新增改动，`acceptance/baseline/` 已包含的转正条款 MUST NOT 出现

#### Scenario: 历史轮次阻断保留

- **WHEN** 规划按审查发现修订
- **THEN** 各已完成轮次（round-1、round-2、round-3 及更晚）的 frontier、verdict 与报告 SHALL 原样保留
- **AND** 后续独立审 SHALL 新开编号递增的轮次，SHALL NOT 回写任何已完成轮次

#### Scenario: 仅末轮放行可进 F

- **WHEN** 独立审任一非末轮仍阻断，或末轮 frontier 非空、verdict 不为放行
- **THEN** 本变更 SHALL NOT 进入 F 收尾

#### Scenario: F 只认末轮

- **WHEN** F3 核验独立审证据
- **THEN** 核验 SHALL 只检查编号最大的当前轮次
- **AND** 历史轮次的放行或阻断 SHALL NOT 替代末轮结论

## MODIFIED Requirements

### Requirement: c75 症状直译锚启动门

启动门 SHALL 以用户视角的直译测试红锚为准，红因 MUST 是行为失败而非编译失败；完整回滚必红、修复必绿的双证据 SHALL 入 F3 run notes。具体隔离参数、窗口数值与 reserve 细节 SHALL 留在 ADR/run notes，MUST NOT 写入 Requirement 正文。

#### Scenario: 未出红证即改行为被拒

- **WHEN** 直译锚尚未在基线树产出行为红证
- **THEN** 行为修改 SHALL NOT 进入实施；交付物缺红证视为启动门未过

#### Scenario: 隔离复现与只声明折叠窗同入启动门

- **WHEN** W0 复跑 S1（c75 隔离复现：回放窗与 `context_window` 同值声明、无输出限、输入接近窗口 → 放行）与 S4（只声明回放窗 → 门闭整包）
- **THEN** S1 的红因 MUST 命中凭空按窗口比例预留输出余量而拒发，S4 的红因 MUST 命中派生门开拒发，两次均 MUST NOT 是编译失败
- **AND** S2（输出限真发）先以现状锚钉 `served.MaxTokens==nil`，其红→绿在新增字段同单内完成

#### Scenario: 回滚即红

- **WHEN** F3 完整回滚本变更复跑 S1
- **THEN** S1 SHALL 红（凭空预留输出余量 → 输入预算不足 → 拒发）；修复后 SHALL 绿（不预留 → 输入预算等于声明窗口 → 放行），两次证据入 run notes

## REMOVED Requirements

### Requirement: 预算门唯一来源（乙）的编排守护

**Reason**: `replay_window` 与请求预算门均已退役。预算门开 ⟺ `context_window>0` 的守护失去对象；`context_window` 现为 session 上下文容量声明，未声明时拒绝 Boot，而非“门闭整包发送”。

**Migration**: 现行约束见 `config-hot-reload`「远端声明必显式 context_window」与 `plugin-mounting`「`plugins:` 声明定制内置并响亮失败」。`orchestration`「契约守护」的 Scenario 后附勘误指向现行权威，其历史 body 不改写。

### Requirement: 预算归位 rename 与注册表同原子单

**Reason**: 该条款约束的是 `max_tokens`→`replay_window` 的一次性 rename，已随 #39 合入完成；`replay_window` 现已删除，条款不再有约束对象。

**Migration**: 注册表的现行守护见 `code-documentation`「预算契约文档同步」；编排层只保留依赖、触碰集与合并规则，不复制产品合同。
