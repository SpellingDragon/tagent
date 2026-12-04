# 01 设计：配置、折叠与绑定

## 取舍

| 决策 | 选择 | 理由 | 替代与未采用原因 |
|---|---|---|---|
| 容量旋钮 | 只留 `context_window` | 它同时是折叠分母与装配上限，语义单一 | 保留 replay_window：两个窗口重复 |
| 摘要预算 | 删除 | 用户裁定不做控制；投影映射仍按 `mappedSummaryRunes` 截行 | 保留字节界：概念债 |
| 归档根 | ledger 单一 `ResolveArchiveRoot` helper，落在引擎唯一开点 `OpenAtomicStore` | `OpenAtomicStore` 是 journal 的唯一开点（`OpenTier`、`migrate.go`、`scripts/fold-cold-root` 均经它），落在开点则 `MemoryPlanOf`、直开引擎与直写 `OpenTier` 共用同一默认派生、路径规范与错误族；只对持有归档面的 journal/localfile tier 生效 | 只落在 `OpenTier`：引擎直开绕过默认派生，checkpoint 批只封段不搬迁；两层各自派生：默认值与同根判断漂移 |
| 路径比较 | 先 `filepath.Abs` 再 `filepath.Clean` | 尾斜杠、相对段与符号路径书写不改变同根语义 | 字符串比较：`/data/` 与 `/data` 误判 |
| 绑定刷新 | `config_change(binding)` → `loop.CommitFactFor` → PostCommit 观察者 | 复用既有事实与 After pass，消费后即时刷新，不另立热更通道 | attach 路径就地刷新：绕过事件，双写 |
| 观察者范围 | run 级内置 `replay-window` | 与 `compress-consumer` 同形，进入每个 agent 管道 | host 侧直接改 run：破坏三挂点 |
| 请求预算门 | 整条退役 | 折叠已限制历史体积；固定提示由部署者保证 | 保留拒发：第二道控制 |
| 长上下文熔断 | 只删机制与 `FuseLimits.LongContextTokens` | 与 `context_window` 重叠，且新增审批文档字段；配置键删除归 01.101 | 只关缺省：旋钮仍在 |
| 同 session 多 agent | 完整 `event.Address` | projection、窗口、请求与 checkpoint 必须属于同一 agent+session | 按 session 取最小 agent：跨链折叠 |
| 判定与执行 | request 携带 `FoldWindow` 快照 | 热更可在两步之间换窗，执行不得改用新窗口解释旧判定 | 执行时重读窗口：跨代执行 |

## 生命周期三问

- 谁在生产调用：`loadHostDocument`/`DecodeStrict` → `MemoryPlanOf` → ledger 归档根 helper → 引擎开点 `OpenAtomicStore` 与直写 `OpenTier`；热更新 `publishDeclared` 后落 `config_change`，loop After pass 触发观察者并即时刷新 scoped 窗口。
- 失败后：非法声明在开档前拒绝；显式归档根同根返回 `ErrArchiveConfig`，不得复用 `ErrMemoryDeclaration`；`ErrMemoryDeclaration` 继续承载既有空声明、半 storage tier、agent 与顶层 tier 冲突、engine 冲突、engine 无 store 等 memory 声明错误，并承载 memory agent 缺正数 `context_window`；binding 事实提交失败由热更新报告 held，旧窗口不变；观察者失败记 gap，不回滚已发布配置。
- 重开与后续写：窗口不写盘，重开后按当前声明 attach；同一 binding 事实重投幂等。旧 judgment 无快照时按当前声明重判或跳过，不拿新窗口执行旧判定。

## 锚

- 01.101：α⁺ `TestOpenTierDerivesArchiveRootByDefault`（引擎开点与直写 `OpenTier`）、`TestMemoryPlanDerivesArchiveRootAndRequiresContextWindow`；α⁻ `TestRemovedBudgetKeysAreUnknown`（已预置；五例均由本叶负责）；αᶜ `TestHostDocumentDecodesDeployedYamlWithoutRemovedKeys`（已预置；经 `loadHostDocument` 与 `MemoryPlanOf` 读合成 YAML，除 type/root 外断言规范化 `ArchiveRoot == <clean path>.archive`）、`TestDeployedYamlDecodesAfterKeyRemoval`（已预置；读仓库部署 yaml，当前因 `replay_window:` 活键红）。新增（基线与工作树均不存在）：`TestArchiveRootEqualToPathIsRefused`（期望 `ErrArchiveConfig`）、`TestArchiveRootTrailingSlashEqualsPathIsRefused`、`TestOpenTierRefusesArchiveRootEqualToPath`、`TestMemoryTierWithoutContextWindowIsRefused`；既有回归 `TestFoldWindowSemanticsUnchanged`；压缩摘要锚按 replay 包可断言形态改写。
- 01.102：α⁺ `TestRequestSendsWholeAfterFold`（新增）；α⁻ `TestProjectionBudgetStillTruncates`（已预置；前提固定为“折叠未完成”——禁用 age fold 或更大窗口）；αᶜ `TestSymptomAnchorUnifiedRequestBudget`。
- 01.103：α⁺ `TestStormPropagationFuse`；α⁻ `TestLongContextFuseRemoved`（已预置，基线绿；删除红证据由既有 `TestLongContextFuse` 承担）；αᶜ `TestResponseCallCapFuse`。
- 01.104：α⁺ `TestBindingChangeRefreshesHeldSessionWindows`（新增）；α⁻ `TestNonBindingConfigChangeLeavesWindows`（已预置）；αᶜ `TestContextWindowHotChangeAppliesToLiveSession`（已预置；验证前置含 01.102 的预算门删除）；回归 `TestRestartColdStartRecomputesTheWindow`、`TestReloadPublishesTheHotFieldsAsOneGeneration` 与 builtin 目录 8 个实例断言。
