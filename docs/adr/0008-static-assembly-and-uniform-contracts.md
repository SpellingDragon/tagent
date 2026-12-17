# 静态装配与统一度量衡契约

**Status**: accepted（ADR-0008 正式废止 ADR-0007，退回 ADR-0004 的启动期一次性静态不可变装配）

## Context

仓库在长期迭代中沉积了三类结构性债务：

1. 大量非 ADR 文档、历史规格与文档/形状棘轮门禁形成双向死锁：代码演进需要同步过期散文，门禁又以文档计数、形状预算与文档锚约束代码注释，注释中的 `// 契约: docs/...` 索引锁链与生产包内嵌 `skeleton_assert.go` 断言文件只维护文档形状而非行为事实。
2. ADR-0007 引入的运行期多代热更垂直柱（`GenRegistry`、`Publisher`、`Reload`、`ModelLease` 及在线发布审批门）横跨五个域，为低频配置修改维持多套代际状态机与模型租约桥，带来候选期全局状态污染与模型解析断裂。
3. 核心接口碎片化：事实存储、阶段钩子、消费者恢复与插件挂载各自生长出互不兼容的签名、裁决枚举、特权豁免切片与专属 schema 节，阻碍内置与外部特性按同一组合规则接入。

## Decision

### 1. 废止 ADR-0007，退回 ADR-0004 静态装配

- **ADR-0008 supersedes ADR-0007**：物理移除运行期多代热更垂直柱与在线发布审批门；`runtime/state.Bindings` 在进程启动期一次性构建，作为不可变只读绑定表服务全生命周期。
- 装配遵循 **ADR-0004** 的插件注册表模型，但注册表只在启动期解析一次；配置变更通过外部进程优雅排空重启生效，不在进程内叠加代际状态机。

### 2. 抛弃非 ADR 文档负债与文档/形状棘轮

- 仓库长期文档面精简为 `docs/adr/0001..0008.md`、两份与现行代码同构的精炼参考（`docs/ARCHITECTURE.md`、`docs/LINT_AND_CI.md`）、根目录 `README.md`、各独立示例/基准目录的 `README.md` 与 `LICENSE`；运行期提示词与技能资产照常保留。
- 物理移除 `openspec/specs/`、历史沉积的旧 `openspec/changes/archive/` 与滞留变更、`docs/{wiki,api,demos,notes,archive,*.md}` 散文负债、根 `GLOSSARY.md`/`README.en.md`/`CONTRIBUTING.md`/`CHANGELOG.md`、27 份生产包内嵌 `skeleton_assert.go` 与全部 `// 契约: docs/` 索引锁链注释。
- 物理移除文档与形状棘轮门禁（`check_doc_budget`、`check_doc_links`、`check_spec_hygiene`、`gen_godoc`、`check_concept_budget`、`check_vocabulary_alignment`、`check_product_surface`、`check_window_bounds`、`package_layout`、`check_runtime_structure`）及过期的 `runtime-rebuild` / `event-consumption-integrity` 检查夹具，解除 `comment_policy` 的文档锚强制锁与旧基线棘轮；有效 ADR（0002–0006、0008）、代码、行为测试与结构门禁是唯一真源。

### 3. 在 ADR-0006 三挂点之上确立四大统一度量衡正交契约

1. **6 角色单层 `FactStore`**：`api/durable.FactStore` 作为单一作用域事实存储契约，按 6 个明确角色承接零有损事实写入、扫描、同步与恢复，取消多层嵌套存储与多键拆分套娃。
2. **同构 `PreHook[T]` / `PostHook[T]` 与单一 `Verdict`**：阶段处理器共享同一泛型钩子签名，前置阶段统一返回 `Verdict{Allow, Hold, Deny}` 短路裁决，后置观察者以 `PostHook[T]` 表达，取消多套冲突裁决枚举与插件返回方言。
3. **显式空态 `StatefulConsumer`**：检查点恢复按 `(consumer, scope)` 二维独立追踪单一水位，零待办以显式空态整块替换，彻底移除 `fallbackSlices` 内置豁免名单与全局一维 `restoredSlices` 误判。
4. **参数化 `PluginMount` / `Module` 注册表**：插件挂载声明以参数化 `PluginMount` 与 `Module` 注册表统一解析，取消特性专属 schema 节与装配根专属解析路径；保留 `tool/spec` 作为规格工具包。

## Consequences

- 正面：文档面归零为有效 ADR 与极简 README，代码演进不再被过期文档与形状计数棘轮绑架；移除热更垂直柱显著削减跨域状态机复杂度；四大契约让内置与外部特性按同一组合规则接入，恢复与管线行为可用单一不变量描述。
- 代价：配置修改需要进程级排空重启，不再支持进程内热更；旧碎片接口与历史文档被物理删除，历史记录只能经 git 历史与保留的 ADR-0001..0007 追溯。
- 边界：ADR-0001..0007 作为历史裁决原样保留，其被取代关系以本 ADR-0008 明示；运行期提示词资产与 `tool/spec` 不在清理范围内。
