## MODIFIED Requirements

### Requirement: 配置热更统一应用模型

配置热更 MUST 以逐 agent 解析默认值后的完整有效配置为基线。既有独立数值热参数（`compress_threshold` / `keep_recent_tasks` / `max_tokens`；`task_terminal_ttl` / `task_default_ttl` 未接线，见 `examples/wechat-bot/tagent.yaml` 的「待接线」注释）与结构指纹字段在同一次混合候选中 MUST 全部准备成功才提交；结构发布不能跳过数值应用，数值应用不能仅修改常驻 entry 或不服务请求的 resident 对象。`context_window`（agent 可见的 session 上下文大小）MUST 归入 binding 变更清单：改动它经指纹触发结构发布并落一条 `config_change` 事实（dimension 为 binding）；该事实被消费时，该 agent 名下全部存量会话的折叠窗口 SHALL 即时刷新为声明的新值，投影不动，下一次折叠判定即按新窗口，MUST NOT 等待 attach 或重启 [C12]。已删除的五个预算键出现在声明中 SHALL 以未知键拒绝 [C4]。

各热参数 SHALL 保留原热应用语义，不为修补对象错位而一律纳入结构指纹。每个 owner SHALL 通过稳定读取入口取得同一已提交应用记录中的完整热参，子调用初始化及在途折叠边界按需读取；一次压缩内外层使用同一组参数。MUST NOT 靠对全部私有 CM 的后台逐实例 setter 广播维持一致，也不让执行壳自建权威快照。活跃调用登记只服务实际取消／完成责任，不成为热参订阅历史。

实际任务 spawner／TaskManager SHALL 在默认寿命、reaper 回退和终态保留消费点取得有效 TTL。已有任务显式 TTL 和寿命锚点不被重新解释；被移除但排空中的 owner 的最后有效值保留至退出，不因缺定义改默认。字段删除或零值按现有规范化规则回落，不非零合并遗留旧值。工具输出封顶仍按工具构造期派生，numeric-only 不改写已发布工具。

#### Scenario: numeric-only 更新跨越私有 CM 构造窗口并到达存活调用

- **WHEN** 先热新增 B，再 numeric-only 更新 B，更新与真实 B 调用的私有 CM 构造及下一压缩边界交错，且当前委派使用已发布工具绑定
- **THEN** 发布后开始的 B 调用初始读取有效值，先开始的调用下一压缩边界读取最新完整组，无注册空窗漏更；不必重建结构 generation，新调用和存活调用下一次安全读取使用新参数；实际压缩阈值及任务默认 TTL 正确，回滚走相同消费源；只读 resident getter 不构成通过证据

#### Scenario: 同次修改结构字段与数值字段

- **WHEN** 一次保存修改 entry 的 system_prompt 和子 agent 的 context_window
- **THEN** 全部候选成功后一起经结构发布生效，发布后新建的会话按新阈值折叠；失败时结构及热参源均保持旧值

#### Scenario: 字段删除回落默认

- **WHEN** 删除某 agent 显式设置的 keep_recent_tasks
- **THEN** 实际消费方使用解析默认值，未修改旁支维持原配置，不沿用被删除的值

#### Scenario: 默认 TTL 不改写已有显式任务寿命

- **WHEN** 更新 `compress_threshold`，同时存在使用旧值的存量请求和随后使用新值创建的请求
- **THEN** 新任务使用有效默认值，已有显式 TTL 与寿命锚点保持；回执与真实任务行为一致

#### Scenario: 已删预算键被拒

- **WHEN** 热更新保存的文档中某 agent 或 storage tier 仍写任一已删除的预算键
- **THEN** `DecodeStrict` SHALL 分别以 `ErrUnknownConfigKey` 拒绝本次保存，生效配置与热参源均保持旧值

### Requirement: 远端声明必显式 context_window

`context_window` 是 agent 可见的 session 上下文大小：折叠阈值 = `context_window × compress_threshold`，装配上限 = `context_window`。它不再是请求预算门；固定提示与工具声明在它之外，部署声明 MUST 保证总请求不超过模型窗口。声明 `memory` tier 的 agent MUST 声明 `context_window`，否则启动时以 `ErrMemoryDeclaration` 拒绝——未声明则不折叠，热窗无限增长 [C3]。回放窗 SHALL NOT 以任何键声明；输出限按需以 `max_tokens` 键声明。

远端 yaml SHALL 经 `loadHostDocument` strict 解码（拒未知键）。本 Requirement 只约束仓库内声明；远端部署（pull/rebuild/restart）须另行用户授权。

#### Scenario: 显式 context_window 可折叠

- **WHEN** 远端 yaml 声明 `context_window: 128000`
- **THEN** strict 解码 exit 0，压缩插件挂载，投影体积到 `128000 × compress_threshold` 时折叠

#### Scenario: 声明 memory 而无 context_window 或仍写旧键均拒启动

- **WHEN** 某 agent 声明 `memory` tier 但未声明 `context_window`，或远端 yaml 仍以已删除的回放窗键声明
- **THEN** `MemoryPlanOf` SHALL 以 `ErrMemoryDeclaration` 拒绝启动；`loadHostDocument` SHALL 以 `ErrUnknownConfigKey` 拒启动

### Requirement: 压缩参数同代快照

热更后的压缩参数 MUST 作为同一有效代快照应用：会话折叠窗口（`FoldWindow` 的 ContextWindow/CompressThreshold/KeepRecentTasks 及派生 `VolumeThresholdBytes`）MUST 在一次应用中同步换装 [C13]。live compress request SHALL 携带判定时的 `FoldWindow` 快照进入 consumer pending，`Execute` SHALL 使用该快照，MUST NOT 在执行时重读当前窗口解释旧判定。热更落在判定与执行之间时，执行仍使用判定时快照。一次执行覆盖多条 judgment 时，plan SHALL 按每条 judgment 所携快照逐条计算，MUST NOT 以一个窗口解释全部 judgment。恢复时没有快照的旧 judgment SHALL 按当前声明重新判定或跳过，MUST NOT 拿新窗口执行旧判定。快照只随 live 请求在内存传递，不改变持久事实身份、JSON 键或链格式。

#### Scenario: binding 改动刷新存量窗口而非 binding 维度不碰窗口

- **WHEN** 运行中把 `context_window` 从 512k 调小到 128k，`config_change(binding)` 事实落链并被消费，随后存量会话提交新事实；同一部署另有一次只改 system_prompt（dimension 为 prompt）的热更
- **THEN** 存量会话的下一次折叠判定与执行 MUST 按新窗口执行，而非沿用 attach 时捕获的旧值导致 no-op；只改 system_prompt 时存量会话的折叠窗口 SHALL 保持不变

#### Scenario: 判定与执行之间热更或跨重启恢复都不换窗口解释旧判定

- **WHEN** 一次折叠判定已写入 live compress request，binding 热更在该 request 进入 consumer pending 之后、`Execute` 执行之前落地；或重启后从持久链恢复一条没有 live 快照的旧 compress judgment，当前声明已更换窗口
- **THEN** pending SHALL 保留判定时 `FoldWindow`，执行 SHALL 用该快照生成产物，MUST NOT 按热更后的新窗口放大、缩小或跳过该旧判定（`TestBindingChangeDuringFoldUsesOneWindowGeneration`）
- **AND** 恢复的旧 judgment SHALL 按当前声明重新判定，判定不成立时跳过，MUST NOT 直接使用当前窗口执行旧判定（`TestRecoveredJudgmentUsesCurrentWindowOrIsSkipped`）

### Requirement: 死字段清除与指纹归位

无行为消费者的声明字段 SHALL 删除：`AgentSpec.Params`（free-form float map）的全部引用皆是声明面自身 machinery（decode/clone/fingerprint）与一个 reload 日志标签，无独立行为需求，MUST 删除及其伴生引用。删除后规范指纹 SHALL NOT 再含该字段；`ToolRef.Params`（string map，工具引用参数）是独立字段，MUST NOT 连带删除。

容量字段的改名 SHALL 改变规范指纹编码，触发结构 republish 属预期；热参语义 MUST NOT 因改名改变。

#### Scenario: 指纹负零归一仍成立

- **WHEN** 删除 Params 后以 Temperature 字段测负零归一
- **THEN** 规范指纹 SHALL 仍把 -0 与 +0 归一为同一编码

#### Scenario: AgentSpec.params 被拒而 ToolRef.params 保留

- **WHEN** 配置声明已删除的 `params` 键，或声明 ToolRef 的 `params`（string map，如 knowledge tool 的 source/tool/max_results）
- **THEN** `DecodeStrict` SHALL 对前者以 `ErrUnknownConfigKey` 拒绝；后者 SHALL 正常解码与消费，MUST NOT 因 AgentSpec.Params 删除而受影响
