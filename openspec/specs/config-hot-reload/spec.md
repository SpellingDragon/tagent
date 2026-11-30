# config-hot-reload Specification

## Purpose

配置热重载的统一应用模型：全部热参数与结构候选在同一次混合事务中准备就绪才提交，结构发布不跳过数值应用、数值应用不落在无人服务的对象上，杜绝半应用代。
## Requirements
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

### Requirement: 压缩参数同代快照

热更后的压缩参数 MUST 作为同一有效代快照应用：会话折叠窗口（`FoldWindow` 的 ContextWindow/CompressThreshold/KeepRecentTasks 及派生 `VolumeThresholdBytes`）MUST 在一次应用中同步换装 [C13]。live compress request SHALL 携带判定时的 `FoldWindow` 快照进入 consumer pending，`Execute` SHALL 使用该快照，MUST NOT 在执行时重读当前窗口解释旧判定。热更落在判定与执行之间时，执行仍使用判定时快照。一次执行覆盖多条 judgment 时，plan SHALL 按每条 judgment 所携快照逐条计算，MUST NOT 以一个窗口解释全部 judgment。恢复时没有快照的旧 judgment SHALL 按当前声明重新判定或跳过，MUST NOT 拿新窗口执行旧判定。快照只随 live 请求在内存传递，不改变持久事实身份、JSON 键或链格式。

#### Scenario: binding 改动刷新存量窗口而非 binding 维度不碰窗口

- **WHEN** 运行中把 `context_window` 从 512k 调小到 128k，`config_change(binding)` 事实落链并被消费，随后存量会话提交新事实；同一部署另有一次只改 system_prompt（dimension 为 prompt）的热更
- **THEN** 存量会话的下一次折叠判定与执行 MUST 按新窗口执行，而非沿用 attach 时捕获的旧值导致 no-op；只改 system_prompt 时存量会话的折叠窗口 SHALL 保持不变

#### Scenario: 判定与执行之间热更或跨重启恢复都不换窗口解释旧判定

- **WHEN** 一次折叠判定已写入 live compress request，binding 热更在该 request 进入 consumer pending 之后、`Execute` 执行之前落地；或重启后从持久链恢复一条没有 live 快照的旧 compress judgment，当前声明已更换窗口
- **THEN** pending SHALL 保留判定时 `FoldWindow`，执行 SHALL 用该快照生成产物，MUST NOT 按热更后的新窗口放大、缩小或跳过该旧判定（`TestBindingChangeDuringFoldUsesOneWindowGeneration`）
- **AND** 恢复的旧 judgment SHALL 按当前声明重新判定，判定不成立时跳过，MUST NOT 直接使用当前窗口执行旧判定（`TestRecoveredJudgmentUsesCurrentWindowOrIsSkipped`）

### Requirement: 热更回执报告 effective 状态

每次配置应用 MUST 报告 desired/effective、结构 generation、实际应用范围和保持／拒绝原因，以及可验证的退役引用与 owner 状态。应用成功意味着消费源已安装且后续行为使用该值，不等同于调用一次 resident setter。lastAppliedAt SHALL 表示完整配置最近成功应用时间（含 numeric-only），lastPublishedAt SHALL 单独表示最近结构发布／回滚时间。失败不推进成功时间。

#### Scenario: 热更回执核对

- **WHEN** 任一次热更完成
- **THEN** 回执中的预算和 TTL 能与真实子模型／任务行为互证，失败明确未生效，排空者明确保持而非 applied

#### Scenario: 数值应用不伪造结构发布时间

- **WHEN** numeric-only 修改成功且结构绑定不变
- **THEN** lastAppliedAt 与完整 effective 配置更新，lastPublishedAt 和结构 generation 不推进

### Requirement: 执行代绑定完整性
结构热更换入新 executor 时，新代对象 MUST 完成对常驻状态的绑定后才视为成功：工具 wrapper 的 parentProjection MUST 指向常驻投影（非新壳空投影）；system prompt getter MUST 按执行代不可变快照读取；常驻 cm 的 execCfg MUST 更新为生效代配置。

被钉委派（继承发起调用租约的子跳）的验收 MUST 按**回合身份**取该跳的答案，MUST NOT 以"发布后第一条新答案"之类的顺序下标代表被测跳：发布抬起的通知回合会在新代面上产生同类答案，其到达顺序不是被测属性。

#### Scenario: 热更后子 agent 自动上下文注入
- **WHEN** 结构热更成功后调用支持 event_keys 的子 agent 且未显式提供 event_keys
- **THEN** 自动上下文注入 MUST 与热更前等价（读取常驻投影而非空投影）

#### Scenario: 被钉跳的验收锚定被钉跳本身
- **WHEN** 一轮子调用在发布前被挂起，发布后通知回合与它各自产生一条同类答案
- **THEN** 验收 MUST 只取被挂起那一轮的答案来断言代际，且 MUST 在断言前确认该答案已出现；通知回合的新代答案 MUST NOT 被当作被测跳的答案，也 MUST NOT 替它达标

### Requirement: 首代可回滚

热更 reloader MUST 在安装时保存启动代有效配置快照；第一次结构热更成功后 Rollback MUST 可用（不得因无上一代快照而失败）。

回滚 SHALL 复用同一条发布路径并从上一份**完整有效配置**（结构 + 热参数）重建为**新 generation**；MUST NOT 保存旧执行器作为恢复依据（见主 spec「数值与结构共享完整有效配置回滚记录」）。

#### Scenario: 首次热更后立即回滚

- **WHEN** 进程启动后的第一次结构热更成功，随后调用 Rollback
- **THEN** 回滚 MUST 恢复到启动代配置并再次可用，不得报「无上一代快照」

#### Scenario: 回滚产生新代而非复用旧执行器

- **WHEN** 一次结构回滚执行
- **THEN** SHALL 产生新的 generation 序号并走同一发布路径，MUST NOT 复用旧执行器对象或旧 generation 序号

### Requirement: 数值与结构共享完整有效配置回滚记录

每次语义有变化且成功的应用 SHALL 更新协调器当前／上一份完整有效配置，numeric-only 不能只更新运行对象而保留过期回滚配置。Rollback SHALL 从上一份完整配置走同一候选事务，同时恢复结构和热参数并发布新 generation；失败两轴均不部分生效，不保存旧执行器作为恢复依据。

回滚在途场景的验收 MUST NOT 被发布抬起的告警轮劫持或替达标：在途窗口 SHALL 以被拦截调用的直接观测（park 状态）钉住，谓词与断言 SHALL 锚定完成事件增量而非历史存在性；MUST NOT 依赖告警轮排空计数阈值（告警轮可多枚且可合批，阈值不可靠）。

#### Scenario: 数值更新后的完整回滚

- **WHEN** G1 的完整配置先经历一次 numeric-only 成功更新，随后执行 Rollback
- **THEN** 原结构与上一份数值配置一起恢复并产生新发布序号；真实子调用及任务默认值与回滚记录一致，进行中结构绑定不被迁移

#### Scenario: 回滚在途验收不被告警轮劫持

- **WHEN** 结构热加（或任何会发告警轮的发布）后立刻注入用于构造在途窗口的输入
- **THEN** 该用例 MUST 以 park 观测确认在途窗口真实存在（被拦截的调用在回滚时刻确属进行中，与轮归属无关），断言所等的完成事件 MUST 只能由在途调用或其后续输入产生

### Requirement: 重入的执行视图与目标解析同源

存储任务的重入（经 `send{target:{task}}`）MUST 在**解析所选的那张执行视图**上运行：解析出目标 wrapper 后，重入 MUST arms 该 wrapper 所声明的子代绑定（与一次正常 `Call` 同源），MUST NOT 仅携带属主面的租约直连子 agent 运行。

判据：一次重入实际使用的提示词/模型/工具配置 MUST 等于解析那一代所声明的子代配置。由重入面的两条解析分支各自保证——有发起者时按发起代解析并 arms 发起代声明的子绑定（重入留在自己那一代）；无发起者时按生效面解析并 arms 生效面声明的子绑定（重入到达新发布面）。

声明代不可用（该代已收敛关闭）时，重入 MUST 在产生任何模型调用之前具名拒绝，并释放已取的属主租约，不留悬挂引用。

#### Scenario: 无发起者的重入落到新发布面

- **WHEN** 子 agent 任务被派生后，新一代修改了该目标（仍被路由），随后在无在途发起调用的上下文里 relaunch
- **THEN** 该次重入 MUST 由新面的子 agent 服务（产物携带新代标识），MUST NOT 回落到出生代配置
- **AND** 断言的满足 MUST 只能由重入本身产生：不存在与重入无关的告警轮替它达标

#### Scenario: 有发起者的重入留在发起代

- **WHEN** 一次 relaunch 骑在仍持租约的在途发起调用上，而新一代已停止路由该目标
- **THEN** 重入 MUST 按发起代解析并 arms 发起代声明的子绑定，MUST NOT 改投当前生效代

#### Scenario: 目标声明代已关闭时具名拒绝

- **WHEN** 重入解析到的 wrapper 其声明代已收敛关闭
- **THEN** 重入 MUST 在启动任何模型调用之前返回具名错误，且属主租约 MUST 被释放（义务计数可归零，退役排空不挂死）

### Requirement: 配置热更维度矩阵

控制面的三层语义 SHALL 如此分工：**配置文件是编辑界面**（单向流入：声明哪些维度存在、承载编辑动作，但不是账）；**链上声明事实**（`config.declaration`）是配置真相（身份=规范指纹、Content=规范声明序列化，可回读；大正文按既有内容寻址文件事实模式引用）；**唯一发布入口**是生效路径（发布换代与请求边界从链上声明事实投影实际值；治理裁决、基线复检、发布记录与 Hold 换代 MUST 原样保留）。结构性维度（model/prompt/binding/org.*）的生效经发布换代、事实为其变更流水；FILE 维度的内容以事实为正源（声明只引用路径，正文住在链上）。MUST NOT 存在这三层之外的第四条生效路径——裸文件读、内存直写与旁路 setter 均不构成生效。

每次装载成功后 MUST 提交带载荷的声明事实；每次发布尝试 MUST 落带 result 的链上事实（失败 result 至少区分装载失败、治理拒绝、安装失败）；`/reload` 回执 MUST 读账如实——发布或安装失败 MUST 报失败，MUST NOT 回成功，MUST NOT 以内存状态自证。声明事实与发布记录 MUST 携带代号与前后关系；绑定代与模型版本两个切换点的窗口内决策组合 MUST 账面可查。重启对账 MUST 以文件指纹与链上最新声明指纹判定：一致即静默（零发布、绑定代不前进）；文件较新 MUST 自动走唯一发布入口；链较新时 MUST 以链为准并记录文件滞后，MUST NOT 用陈旧文件覆盖链（不漂移）。

每个子 agent 配置维度 SHALL 归属且仅归属一条热通道：**FP 代际面**（视图变更，下回合生效、在途钉定；入口移动与代理集合增删属此面——随发布换代生效、在途回合保持旧视图、移除代理的地址对新输入具名拒绝）、**SRC 源拉取面**（参数变更，下一次消费即生效）或 **FILE 事实面**（文件是声明来源，其变更落 `config_change` 事实（dimension=file），消费边界从事实投影，如 prompt 正文与 mcp_servers）；或明示的 **RESTART 拒**（目录/端点类不可迁移资源，拒绝即正确行为）。维度归属与消费点 SHALL 以矩阵形式登记，每行 SHALL 携带代码行号或测试名证据；**携带而消费点未读＝假热更**，SHALL 视为缺陷而非"部分支持"。（三通道划分系域 01 执行期情报 C1 回写：初稿"FP/源"二分与既有 FILE 懒读通道冲突，不得为凑二分法拆毁既有机制）

FILE 变化 SHALL 落 `config_change` 事实（dimension=file）并在**请求边界**从事实投影生效并固化实际版本：MUST NOT 裸读文件绕过事实，MUST NOT 等待 register、后验评估或结构前置质量门；在途请求 MUST NOT 被半途拼接新内容，后续请求 SHALL 读到新版本。FILE 变化 MUST NOT 触发结构 generation 换代。

#### Scenario: 已登记维度的消费点有契约测

- **WHEN** 矩阵中任一维度标记为 SRC 或 FILE 拉取/懒读通道
- **THEN** 该维度 SHALL 存在断言"消费点读到解析值/重读值"的契约测试，测试名登记于矩阵行

#### Scenario: 新维度接入有唯一路径

- **WHEN** 后续变更新增任一配置维度
- **THEN** 该维度 SHALL 经"FP 子集入列"、"源加字段+消费点读"或"文件懒读"三者之一接入，SHALL NOT 新增第四种机制或 push/订阅/广播通道，且矩阵 SHALL 增行登记

#### Scenario: 文件正文变化直接生效

- **WHEN** prompt/skill 文件在两次请求之间被修改
- **THEN** 该修改 SHALL 落 `config_change` 事实（dimension=file），下一请求边界 SHALL 从事实读取新版本并固化；结构 generation SHALL NOT 变化；在途请求 SHALL 保持其已固化版本

#### Scenario: 安装失败回执读账

- **WHEN** 新代已发布而模型重建或安装失败
- **THEN** 链上落 `install-failed` 发布事实，/reload 回执返回失败与具名原因，MUST NOT 返回成功

#### Scenario: 跨维窗口可查

- **WHEN** 一次发布同时切换绑定代与模型版本
- **THEN** 按代号读取发布记录即可还原该窗口的"哪一代绑定 × 哪一版模型 × 各维生效结果"

#### Scenario: 重启一致静默

- **WHEN** 进程重启时文件指纹与链上最新声明指纹一致
- **THEN** 零发布、绑定代不前进，不产生新的发布记录

### Requirement: 提交点记录即消费值

org 热更在提交点把某 agent 的热参记为 `applied` 时，该 agent 的消费侧（压缩预算/keepRecent 等热参读路径）SHALL 解析到同一值；SHALL NOT 存在第二份可被独立写入而未随提交点刷新的热参权威。构造期值 SHALL 仅作为「源缺席」时的兜底，一旦源提供值，读路径 SHALL 以源为准。同一进程内重复执行（含多轮换代与多次 numeric-only）SHALL 保持该不变量。

#### Scenario: applied 即可被消费读到

- **WHEN** 一次 numeric-only 发布把某 agent 的 keepRecent 从 2 改为 7 并记为 applied
- **THEN** 该 agent 的 `OrgKeepRecent()` 与压缩动作解析到的值均为 7，无一侧仍为 2

#### Scenario: 重复执行下不变量仍成立

- **WHEN** 同一进程内该场景连续执行 12 轮（每轮含一次结构发布与一次 numeric-only）
- **THEN** 每一轮的 applied 值与消费读值都一致，无轮次退化到构造值

### Requirement: 结构变更与文件直接生效分路及错误原因链

结构变更（模型/工具/插件/任务策略/资源引用/memory）与文件变更（prompt/skill）SHALL 共用 `config_change` 事实通道（dimension 区分）：结构变更 SHALL 走 `config.DecodeStrict → config.Fingerprint → Run.Publish → state.Publisher.Publish`（候选装配、基线复检、治理裁决、台账提交后一次切换）并落对应维度事实；文件变更 SHALL 落 dimension=file 事实并在下一请求边界生效，MUST NOT 裸读文件绕过事实。结构性变化 MUST NOT 借文件通道绕开前置检查，文件变化也 MUST NOT 被宣称经过前置质量门。

结构路径失败时系统 SHALL 保留**错误原因链**（源文件 → 归一行 → 具名原因），使失败可定位；MUST NOT 以笼统「reload 失败」吞掉原因。

#### Scenario: 两条路径互不绕门

- **WHEN** 同时发生一次 prompt 文件修改与一次工具声明修改
- **THEN** 文件修改直接生效（不进前置门），工具声明修改 SHALL 经前置检查后才提交；两者作用范围 MUST NOT 混淆

#### Scenario: 结构失败保留原因链

- **WHEN** 一次结构变更被前置检查拒绝或解析/构造失败
- **THEN** 生效绑定 SHALL 保持旧态，且回执 SHALL 携带可定位的具名原因与归一行，MUST NOT 只报笼统失败

#### Scenario: 不借文件通道绕门

- **WHEN** 某变更试图以「仅改文件正文」的方式引入结构性差异
- **THEN** 该结构性差异 SHALL NOT 通过文件通道生效，须走结构路径经前置检查

### Requirement: 模型替换的幂等与在途稳定

模型替换 MUST 以租约版本为动作身份：请求替换的版本与当前生效版本相同时，替换 MUST NOT 再次重建发布链、MUST NOT 推进 generation、MUST NOT 重新安装执行器；结果 SHALL 可判定为 no-op 或具名结果（`ErrLeaseVersionHeld` 只是现行实现的一种语义，不得反推公共 `Reload` 必须报错）。替换候选的重建或发布失败时，生效绑定 MUST 保持旧版本，回执 SHALL 携带具名原因与失败阶段；MUST NOT 部分安装新模型，MUST NOT 把失败记为已生效。替换成功后，已开始的模型流 SHALL 保持其开始时的版本绑定直至终态，MUST NOT 被迁移或半途换绑；替换完成后新发起的请求 SHALL 取新生效版本。版本判定 MUST NOT 以「最近一次替换时间」或模型名内容比较代替租约版本。

#### Scenario: 同版本重复替换不重复发布/安装（失败）

- **WHEN** 对同一租约版本重复发起替换
- **THEN** 第二次替换 MUST NOT 产生第二次重建、第二次安装或第二条发布记录，generation 与生效绑定保持不变
- **AND** 结果 SHALL 可判定（no-op 或具名结果），且新发起请求的版本绑定 MUST NOT 因重复替换而改变

#### Scenario: 替换失败不安装（失败）

- **WHEN** 新版本候选在重建或发布阶段失败
- **THEN** 生效绑定 MUST 保持旧版本，回执 SHALL 给出具名失败原因
- **AND** 后续请求 MUST 继续由旧版本服务，不得出现半安装态

#### Scenario: 在途流保持开始版本

- **WHEN** 一条模型流在替换前开始、替换成功后才结束
- **THEN** 该流 MUST 全程使用其开始时的版本绑定
- **AND** 替换后新发起的请求 SHALL 取新生效版本

#### Scenario: 替换后新请求取新版本

- **WHEN** 替换成功且 generation 推进后发起新请求
- **THEN** 实际请求 MUST 绑定新生效版本，并以请求侧可见证据断言
- **AND** MUST NOT 以替换回执自证代替请求侧证据

### Requirement: 死字段清除与指纹归位

无行为消费者的声明字段 SHALL 删除：`AgentSpec.Params`（free-form float map）的全部引用皆是声明面自身 machinery（decode/clone/fingerprint）与一个 reload 日志标签，无独立行为需求，MUST 删除及其伴生引用。删除后规范指纹 SHALL NOT 再含该字段；`ToolRef.Params`（string map，工具引用参数）是独立字段，MUST NOT 连带删除。

容量字段的改名 SHALL 改变规范指纹编码，触发结构 republish 属预期；热参语义 MUST NOT 因改名改变。

#### Scenario: 指纹负零归一仍成立

- **WHEN** 删除 Params 后以 Temperature 字段测负零归一
- **THEN** 规范指纹 SHALL 仍把 -0 与 +0 归一为同一编码

#### Scenario: AgentSpec.params 被拒而 ToolRef.params 保留

- **WHEN** 配置声明已删除的 `params` 键，或声明 ToolRef 的 `params`（string map，如 knowledge tool 的 source/tool/max_results）
- **THEN** `DecodeStrict` SHALL 对前者以 `ErrUnknownConfigKey` 拒绝；后者 SHALL 正常解码与消费，MUST NOT 因 AgentSpec.Params 删除而受影响

### Requirement: 远端声明必显式 context_window

`context_window` 是 agent 可见的 session 上下文大小：折叠阈值 = `context_window × compress_threshold`，装配上限 = `context_window`。它不再是请求预算门；固定提示与工具声明在它之外，部署声明 MUST 保证总请求不超过模型窗口。声明 `memory` tier 的 agent MUST 声明 `context_window`，否则启动时以 `ErrMemoryDeclaration` 拒绝——未声明则不折叠，热窗无限增长 [C3]。回放窗 SHALL NOT 以任何键声明；输出限按需以 `max_tokens` 键声明。

远端 yaml SHALL 经 `loadHostDocument` strict 解码（拒未知键）。本 Requirement 只约束仓库内声明；远端部署（pull/rebuild/restart）须另行用户授权。

#### Scenario: 显式 context_window 可折叠

- **WHEN** 远端 yaml 声明 `context_window: 128000`
- **THEN** strict 解码 exit 0，压缩插件挂载，投影体积到 `128000 × compress_threshold` 时折叠

#### Scenario: 声明 memory 而无 context_window 或仍写旧键均拒启动

- **WHEN** 某 agent 声明 `memory` tier 但未声明 `context_window`，或远端 yaml 仍以已删除的回放窗键声明
- **THEN** `MemoryPlanOf` SHALL 以 `ErrMemoryDeclaration` 拒绝启动；`loadHostDocument` SHALL 以 `ErrUnknownConfigKey` 拒启动
