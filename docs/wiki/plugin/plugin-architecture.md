# tagent/plugin：七端口材料流与窄口扩展点

`api/plugin` 是一条**材料流**的声明。框架在七处注入差异化能力——执行前的调用变换、调用裁决与出站交付裁决，请求装配时的环境块贡献，提交后的观测、呈现与压缩触发。一个插件是一个注册单元：报告一个稳定名字与**恰好一个**端口，实现那个端口的**一个**窄接口，并以一份 `Material` 声明它读哪面材料、什么时候读、失败留下什么。

<a id="overview"></a>
## 一、词汇与窄接口

端口是具名常量，常量名就是它代表的转向——**读的那一面材料挨着答的那一面产物**；每个端口钉死一种时机与它能落的失败语义（下表第三列即各端口的 `Material` 契约）：

| 端口（`plugin.Port` 常量值） | 窄接口 | `Material`：时机 / 失败语义与判据 |
|---|---|---|
| `call->call` | `TransformCall` | **pre-side-effect / fail-closed**；副作用之前、准入之前，每 call 一次；可改工具名与参数，**不得改 call 身份**（`CallID` 与已解析信任域），改了以 `ErrCallIdentityChanged` 具名拒 |
| `call->ruling` | `RiskAssessor` + `Governor` | **pre-side-effect / fail-closed**；同一裁定的两张脸：`AssessRisk` 出 grade，`Governor` 在 grade 上出唯一执行前裁定；grade 只读一次，绝不重算 |
| `delivery->ruling` | `DeliveryRuler` | **pre-side-effect / fail-closed**；出站正文发送前每交付一次；`Rule` 裁决 `allow`/`record`/`hold`（`hold` 挂起等宿主批准，批准前渠道不接收），不得自行发送或绕过自己作出的挂起 |
| `request->environment` | `EnvironmentInject` | **read / fail-closed**；请求装配的 InjectEnvironment 趟；每块是一个产物，回查发起它的请求；不写运行时、不改请求 |
| `fact->observation` | `PostCommitObserver` | **post-commit / record-gap 或 preserve-obligation**；事实的规范提交**之后**，只读旁路；失败记具名 gap 或保留义务，不回滚、不重跑、不写事实 |
| `fact->view` | `FinalPresenter` | **post-commit / report-loss**；为渠道渲染呈现文本并回答是否被丢弃；**丢弃必须报告**，不撤回事实 |
| `fact->compression` | `CompressTrigger` | **post-commit / preserve-obligation**；已归档压缩请求的 TriggerCompress 趟；请求身份与 subject 保持原样，本面不压缩、不退役请求 |

七个端口就是闭表：`validatePort` 是一个 `switch`，七 case 全中返回 nil，其余按名拒（"不是本流的已声明端口"）。`assemble` 也是七 case 具名派发，按端口断言其窄接口（`call->ruling` 可同时接 `RiskAssessor` 与 `Governor` 两张脸），断言不中即"声明的端口没有实现它的窄接口"。**曾经的 Material×Product 九常量矩阵已删**——没有任何一趟按"材料集合"走路；端口常量只表达路由（读哪面材料、答哪面产物），一个面完整的声明是 `Material`。

`Material{Reads, Timing, Failure}` 是一个面的完整声明：`Reads` 是它消费的端口路由，`Timing` 三值（`pre-side-effect` 副作用前／`post-commit` 提交后／`read` 装配读取时）与 `Failure` 四值（`fail-closed` 拒整趟／`record-gap` 记具名缺口继续／`preserve-obligation` 保留欠账／`report-loss` 报产物丢弃）是两条正交策略字段——同一材料可声明不同失败语义，分派按声明走、不由端口名推断。`admitted` 是一张冻结映射，把七端口钉到各自趟能跑的时机与能落的失败：回 error 的趟只能 fail-closed，提交后的趟不返回自己的 error，失败只能落 gap／保留义务／丢弃产物；`fact->observation` 是唯一带两种失败语义的端口（observer-only 记 gap、driver 保义务）。

声明从面本身在装配期读出：`Instance` 只保留 `Name()` 与 `Material()` 两个方法，每个面自陈时机与失败，不保留只报端口的兼容读法或默认回退推导；`validateMaterial` 按名拒绝端口趟跑不了／落不了的时机或失败（回 error 的趟不能被答成 gap，提交后的趟不能拒已提交事实），`assemble` 再按闭表核对实例确实实现了所声明端口的窄接口。

**一个候选注记，不占槽**：`route`（event->ownership：把一条已提交的事件读作"它归谁"的判定）登记为第八端口的候选，只注记不占位——没有常量、没有窄接口、没有派发分支，声明它和声明任何未登记名一样按名拒。开它的条件写着两条：它要判的那层工作关系先存在，并且真有一个消费者声明它；在那之前闭表仍是七个。

红线（`Instance` 的三条）：必须报告自己服务的那一个端口并实现它的窄接口；不得报告未实现其窄接口的端口；不得声明其端口趟跑不了或落不了的材料（一个注册元素只服务一个端口，`call->ruling` 可同时带两张脸）。

落在一趟里的词汇也是契约：`CallPass{Final, Risk, TriggerSource}` 是裁决者拿到的**全部输入**（最终 call、risk face 已出的最强档、派发层声明的触发来源），裁定没有隐藏输入；`RiskLevel` 四档 `low`/`medium`/`high`/`critical`，`Rank()` 是"取最强"与"比阈值"共用的唯一排序；`Disposition` 三值 `allow`/`record`/`hold`——拒不是第四种 Disposition，而是 `Decision.Refused()` 为真、`Denial` 非 nil 的终局结果，所以"挂起"永远不会被读成"拒绝"。

## 二、装配的拒绝（`NewFlow`）

nil 实例、端口不在闭表、材料声明的时机／失败其端口趟跑不了或落不了、端口合法但没实现该端口的窄接口、同一个名字声明两次——各自按名拒绝，不静默修剪，因为一个产物的名字必须溯回写它的那一个元素。`assemble` 末尾再判一次 `servedAny`：声明了端口却一个窄接口都没实现的元素不会静默通过。

## 三、各趟语义

`Before`：每个 transform 在自己的**私有副本**上改正，随后 risk face 在改正后的 call 上打分，pass 回答最终 call、**最强** grade 与触发来源。任一 transform 报错即拒整个 pass（后续面不跑、不裁定、不执行、不记录）。空 grade 不是一种 grade——裁定读作 `RiskMedium`，所以旁边没有 risk face 的 call 仍按普通变更调用被裁。

`After`：先跑全部 observer，再跑全部 presenter。观测失败进 `view.Presentation.Gaps`；presenter 丢弃只丢视图。**pass 不返回 error**：这里的失败只能是 gap、保留的义务或 dropped view，绝不是碰已提交事实的理由。

`TriggerCompress` 与 `InjectEnvironment` 各自成趟：前者驱动一个已归档压缩请求的映射链（失败即拒这次触发，材料不压缩、请求保持待处理，义务仍欠着）；后者按声明序追加环境块（空面必须如实报空，单面失败即拒这次装配）。`JudgeDelivery` 是出站交付前趟：每次发送前按声明序执行全部 `delivery->ruling` 面，空列表放行；任一面报错按 fail-closed 以插件名拒绝，`hold` 或未知处置立即短路（挂起等待宿主批准，渠道不接收），`record` 记账后放行。

`fact->observation` 内部还有一层区分：**observer-only** 只读事实（观测、日志、审计不欠任何工作，失败就是 gap）；**driver** 面被事实要求去启动别人欠的工作（follow-up 回合、一次投递），失败时义务仍欠着，于是回 `ErrObservationObligationRetained`——"观察失败"与"工作还欠着"是必须分开报的两件事。duty 在装配期从面本身读出（`dutyOfObserved`），注册处只声明一次。

driver 面里跨会话派发的那一个还要过**范围门**：随动回合派发前先按宿主文档声明的 agent 名册声明范围（`SettleDriver.DeclareScope`），名册缺席或为空则一次都不派（fail-closed），越界目标具名拒、目标零感知。这与 `send` 那侧的白名单是**同一条成员规则**，不是第二套判据。

## 四、消费者：一次 pass 怎么走到裁决

| 环节 | 位置 | 做什么 |
|---|---|---|
| 组流 | `runtime/agent/loop.go` 的 `dispatch` | `plugin.NewFlow(decision.Binding.Plugins)`——用绑定代携带的实例表组流，loop 不另建一套派发 |
| 前趟 | 同一处，每 call 一次 | `pipeline.Before` 出 pass；被拒的 call 拿到配对结果文本，不进准入 |
| 传导 | 准入路径 | `plugin.WithCallPass(ctx, pass)` 把这一趟压在调用 context 上（键是包私有的 `callPassKey{}`，没有第二个写入口） |
| 裁决 | `assembly/tools.go` 的受理 wrap | `policyRuling` 读回 pass → `Governor.Judge` → 任务受理结论三态（拒 / 挂起 / 放行） |

pass 的消费者到此为止：`CallPassFrom` 只被受理 wrap 读。send 工具不走这一趟——它不出网（唯一职责是跨 task、会话通信），没有投递谱系要取（谱系属于回合正文的出网交付，由派发层按触发源盖章）。

`WithCallPass` / `CallPassFrom` 与端口类型同住 `api/plugin`：它们是**接口的一部分**（"裁决者拿到的那一份输入"），不是调用方的私有约定——把它挪到调用方，就会长出第二个传参约定。

## 五、装配期与派发期的分工

两件事必须分开，否则会长出第二条派发通道：

- **装配期（`assembly/prepare.go`）**只**构造与登记**：每个声明代按 model → tools → prompt → plugins 的顺序取部件，插件工厂回答该 agent 的有序实例表，放进 `state.AgentBinding.Plugins`，并把释放函数登记进候选账目。装配期**不组流**。
- **派发期（`runtime/agent/loop.go`）**只**组流与跑趟**：每次决策用该绑定代的实例表 `NewFlow`，然后逐 call 跑 `Before`。

这样"哪些实例存在"由绑定代决定，"同一 call 按什么顺序被谁处理"由 `NewFlow` 的七 case 派发决定，两处不会各说一套。插件实例本身由宿主经 `WithPlugins` 在装配期构造一次，每代绑定携带同一批实例——热更没有重建插件实例的通路，这一格在[热更新三档](../platform/org-hot-reload.md#restart-required-dimensions)里与工具声明同档。

## 六、与相邻缝的边界

- **交付前审查**（`DeliveryRuler`，`delivery->ruling` 端口）已收口入闭表：它裁决"这条正文该不该发出去"（`Pipeline.JudgeDelivery`，每交付按声明序执行），与工具调用裁决（`call->ruling`）的对象和重试语义仍分开，但同经 `Material` 管线声明与分派（`pre-side-effect / fail-closed`）；契约在[治理分级处置](../agent/governance-enforcement.md#disposition-and-risk)。
- **消费者协议**（订阅 / 投递 / 应用 / 关闭 / 观察的那几个面）不在本篇：它属事件消费器一侧，见 [docs/EXTENSIONS.md](../../EXTENSIONS.md) 第四节"消费器协议：三个实例、五个消费面，一条协议"。
- **记忆写入**：本仓不再有 `MemoryPlugin` / `SummaryPlugin` 这类 `OnEvent` 钩子，事件持久化与摘要视图归记忆写入路径；`plugin` 只留这条材料流。

## 已知缺口与演进方向

| 缺口 | 现状与防线 | 候选方向 |
|---|---|---|
| 顺序契约隐式 | 跨相位依赖（变换必须先于裁决）由 `Before` 的单趟顺序保证；同一端口多个实例按注册序跑，没有 requires / provides 声明 | 装配期校验显式依赖 |
| 闭表与派发是同一份知识写两处 | 新增端口要同时改 `validatePort` 与 `assemble`（都是七 case）；漏改派发会被 `servedAny` 拒掉，但给不出"你忘了派发"的提示 | 由一处生成两张表，或加一条骨架断言钉住两处同步 |
| 端口注册情况不可观测 | "某端口在本进程里没人注册"目前只能读装配代码判断，装配期不给出按端口的实例清单 | 诊断面输出按端口的实例清单（名字 + 端口） |

延伸：[存储概念图](../../demos/storage-concept-map.html)（七端口在 L2 扩展者分层的位置）· [存储时光机](../../demos/storage-time-travel.html)
