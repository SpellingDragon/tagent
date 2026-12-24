# 极简开放内核与有所接受的能力护栏

**Status**: accepted（当前代码态，已落地取代 ADR-0008 / ADR-0009 中关于内置双文件在线轮转、三账本异步任务邮箱、SLRU/CMS 向量缓存、组合根私有模块解析器及在线 RL 换页封存的实现条款）

## Context

在 ADR-0006（三挂点原则）、ADR-0008（静态装配与统一度量衡）与 ADR-0009（特性终点收敛）之后，主线 `main@f6df59f4` 仍保有逾 7.2 万行生产 Go 代码，并在多轮对抗审计中反复暴露两类深层结构矛盾：

1. **内置实现越界自研基础设施，导致状态机接缝反复滋生死锁与脑裂**：
   - 核心异步 `task` 的同一生命周期被拆分为 `runtime/task.MemoryRegistry`、`runtime/state.DurableCommit` 与 `runtime/state.MemoryStore`（邮箱）三套账本、三份快照切片与多把互斥锁，保留了已废止的多代热更席位与多轮续接残余，持续在 `业务 mu <-> checkpoint.scopeFence` 及跨会话 `Restore` 上产生锁序死锁与任务误擦除；
   - `memory/ledger` 在内置文件日志中手搓 `active.log`/`history.log` 在线双文件切换、`rotate.intent` 断电自愈与惰性双索引；`memory/search` 手搓双段 SLRU 与 4-bit Count-Min Sketch 频率素描；`features/rl` 在线手搓请求快照 `swap` 换页、`gen-NNNNNN` 目录状态机与 `seal.json` 校验器。试图在框架内置默认实现中兜底数据库、检索引擎与离线样本文件系统职责，使每次极端边界修补都引入更重的状态机与新的故障面。
2. **现有扩展端口存在“无效开放”与“不安全开放”**：
   - `api/durable.FactStore` 要求实现 `RotateToHistory`（含双文件字节统计）与 `ReadSlice`，将本地双文件物理假设绑定进抽象契约，阻碍外部关系型/嵌入式数据库以极简代码接入；而若将检查点脱离 `FactStore` 另存本地文件，又会在外接数据库时造成事实与快照跨介质无原子性的撕裂；
   - `memory/search.Searcher` 仅有查询口、无增量索引口，且将 `Partitions`/`Scopes` 交给外部实现自行过滤，仅靠文档注释约定防止跨命名空间越权；
   - `api/plugin.ModuleEnv` 被裁剪至仅含 `{AgentID, WorkDir, PromptDir}`，导致需要受权读链或唤醒会话的模块无法经公开契约实现，迫使 `assembly` 为内置 `meditation` 与 `compress` 保留 `WithPortsResolver`、`WithWindowResolver` 私有注入后门；
   - `StatefulConsumer` 在持有 `scopeFence` 期间执行且未在模型上隔离写盘重入，`PreHook` 缺乏不可变身份头校验护栏，子 Agent 与文件工具在缺省配置及动态委派下仍存在沙箱逃逸与权限放大缺口。

## Decision

### 1. 死守三大内核不变量

以下三条不变量由内核强制守护，不下放给外部扩展，也不以局部性能或便利为由妥协：

1. **单一事实因果链与纯派生可丢弃快照**：所有会话事件、核心异步 `task` 状态转移、审批单次核销与出站投递结算，均以单调递增 `Seq` 的事实链为唯一持久真相；`FactStore.Scan` 严格按单调 `Seq` 升序返回，重放（含冷启动恢复与会话历史增量重放）遇 `ErrArchiveCorrupt` 一律 fail-closed 上抛，绝不静默丢弃或降级为空链。检查点永远只是加速冷启动的**纯派生缓存**——严禁任何有状态消费者在检查点中存放无法从链上事实重放恢复的独占“第二真相”（例如 `compress` 仅经零存储写后门的请求边界纯函数 `PreHook` 按段龄确定性折叠上下文，不挂冗余消费者、不向链上回写派生摘要、也不在检查点持久化独占第二真相）；检查点缺失、损坏或版本演进时，系统可通过重放事实链完整重建状态。
2. **核心异步 `task` 单账本闭环**：异步 `task`（非阻塞委派、不阻塞主回合、后台执行完毕回流唤醒父会话）作为一等核心机制保留，但**物理裁除 `DurableCommit` 与 `Mailbox` 第二、第三账本及跨 Scope 反向索引**，收敛为**唯一归属发起会话 `Session(Source)` 的单一 `StatefulConsumer`**，仅围绕 `TaskAdmitted -> TaskSettled -> TaskConsumed` 三类链上事实运转，消除跨会话 `Restore` 擦除与多账本交叉锁。回流严格按**两阶段**执行：先幂等持久化 `TypeFeedback` 反馈事件并完成父回合输出落盘，成功后再核销 `TaskConsumed`（任一前阶段失败均保留未消费态等待重试）；冷启动恢复时同时唤醒刚补写 `TaskSettled(StatusInterrupted)` 的中断任务以及重启前已终态但未消费（`PendingReflow`）任务的源会话。
3. **默认零权限与静态能力边界（Default-Deny）**：多 Agent 命名空间读取边界（`self + read_namespaces`）、未显式声明 `file.base_dir` 禁挂文件写工具、静态委派目标白名单（`ErrTargetUnauthorized`）与静动态委托环检测（`ErrDelegationCycle`）、显式空工具列表（`tools: []`）与只读 `mcp_discover` 边界一律在内核层强制执行，不信任模型入参或外部插件的自觉过滤；物理文件系统与进程隔离归位宿主机操作系统账号管理（`agents[*].exec.user`）。

### 2. 明确五项“有所接受”边界（整块卸除自研重型基础设施与伪沙箱）

框架核心定位为“小而精美”，不追求靠自研状态机在一切极端基础设施场景下兜底，也不在应用层重造操作系统安全边界，明确接受以下五项边界并整块删除对应重型机制：

1. **接受进程崩溃不跨重启“热续跑”进程内协程**：宿主机断电或进程异常终止后，内存中在途的 LLM 请求或子 Agent 协程已物理消亡。冷启动恢复时，内核对链上已 `TaskAdmitted` 但未 `TaskSettled` 的进程内异步任务，**诚实自动补写 `TaskSettled(StatusInterrupted)` 事实**，并连同重启前已终态未消费（`PendingReflow`）任务一并唤醒父会话由模型决策是否重试，不在内核构建分布式持久化工作流重跑引擎（需跨进程存活的外部命令由 `tool/exec` tmux 或外部作业工具以句柄承接）。
2. **接受内置文件存储仅做“单机轻量级诚实日志”**：内置文件版 `FactStore` 每 `Scope` 仅维护单一只追加事实日志与同目录原子覆盖快照文件，**物理移除在线 `active.log`/`history.log` 双文件切换、`RotateToHistory` 与 `rotate.intent` 恢复协议**；遇到帧损坏诚实返回 `ErrArchiveCorrupt` 拒绝静默截断。高吞吐、自动页回收与海量历史归档需求，通过切换开放 `FactStore` 接入 SQLite / Postgres 等成熟存储引擎解决。
3. **接受内置检索仅做“有界近邻兜底”**：内置检索实现 `StoreIndex` 仅扫描受权 `Scope` 的最近有界候选窗口配极简固定容量按作用域公平淘汰缓存，其 `Index` 通过有界异步队列预热向量缓存（绝不阻塞提交观察流，外部/内置索引错误统一转为 `NoteRecordingLoss` 记损隔离），**物理移除双段 SLRU、4-bit Count-Min Sketch 频率素描，并同步下架已无生产数据源的 `recall_trace` 与 `include_parent`**；全历史大规模混合/向量检索通过切换开放 `MemoryIndex` 接入外部检索引擎解决。
4. **接受在线 `rl` 仅做“三挂点薄流式发射器”**：`features/rl` 仅通过三挂点采集与 `DecisionID`、`InputEvents` 及生效采样参数对齐的决策/尝试记录并流式写入开放 `Sink` 接口（默认写单一 JSONL 流），**物理移除在线 `swap` 换页文件管理、`gen-NNNNNN` 目录状态机、`seal.json` 在线校验器与 `features/rl/sample` 回读包**；样本清洗、切分与哈希封存归位离线训练脚本，绝不因样本目录状态阻断宿主启动。同步精简 `runtime/query`，并物理移除依附旧内部重型接口的 `examples/contract/` 与顶层 `bench/`（零凭据微基准归位 `internal/bench/`）。
5. **不做应用层文件/进程沙箱，物理访问控制归宿主机操作系统账号管理**：应用层基于路径字符串或软链深度拦截实现的伪沙箱在宿主机进程共享同一 UID 时既易漏又徒增复杂度。因此**整块卸除 `tool/file` 软链路径伪沙箱（`resolveCanonicalDepth` / `ErrPathOutsideSandbox`）与废弃的 `agents[*].file.read_roots` 配置**（仅保留 `file.base_dir` 作为统一相对路径基准，且未显式声明 `file.base_dir` 时严禁挂载写工具），同时在 `api/config`（`agents[*].exec.user`）、`tool/exec`（按 OS 账号分桶的 `NewDeferredTmuxExecutorForUser` / `WithRunUser`，受控切换且切换失败即 fail-closed 拒绝 `ErrExecUserUnavailable`、严禁静默降级）与 `assembly` 原生支持绑定宿主机操作系统账号，将物理文件与进程隔离归位操作系统内核权限模型。

### 3. 四个安全有效的开放平面（平权有效性铁律 + 内核护栏包装器）

开放设计遵循两条硬判据：
- **有效性判据（零私有后门）**：内置全部 7 个标准模块（`delivery`、`compress`、`approval`、`governance`、`meditation`、`telemetry`、`rl`）必须 100% 仅经 `api/` 公开契约完成装配与运行，**物理清零 `assembly` 中的 `WithPortsResolver`、`WithWindowResolver`、`WithApprover`、`factCommitterBinder`、`recordBGCloser`、`sharedRLModule`、`orderedMountSpecs` 等组合根模块专属后门**。
- **安全性判据（受权能力句柄 + 外层护栏包装器）**：扩展不直接接触裸全局资源，所有隔离与不变量校验在内核包装层强制执行。

具体收敛为四个开放平面：

#### 3.1 持久底座平面：`api/durable.FactStore`（事实与快照同源端口）

- **开放契约**：收缩为存储引擎中立的七方法单一接口——`AppendCommitted(ctx, scope, records...)`、`Get(ctx, scope, id)`、`Scan(ctx, query)`（严格按 `Seq` 单调升序返回）、`ListScopes(ctx context.Context) ([]Scope, error)`、`SaveCheckpoint(ctx, scope, cutSeq, payload)`、`LoadCheckpoint(ctx, scope)` 与 `Close()`（移除 `RotateToHistory` 与 `ReadSlice`，消除 `memory/ledger.ScopeLister` 私有类型断言后门）；在 `assembly` 暴露 `WithFactStore`。检查点与事实通过同一 `FactStore` 端口读写，确保外部 SQLite/Postgres 适配器可在同一存储引擎内维护一致性，避免跨介质撕裂。
- **内核安全护栏**：
  - 所有外部或内置 `FactStore` 实例统一由内核包裹公开护栏 `GuardFactStore`：入站强制 `FactRecord.Validate()` 并计算绑定 `PayloadSHA256`；出站强制校验返回记录的 `Header.Scope == query.Scope`、单调递增 `Seq` 且正文摘要与 `PayloadSHA256` 一致（异常即 fail-closed 返回 `ErrArchiveCorrupt`）；
  - 派生检查点与权威事实链同源异构分离：当 `LoadCheckpoint` 未命中、反序列化/版本校验失败或 `CutSeq > maxFactSeq` 时，丢弃坏快照并退回 `Seq=1` 全链重放重建内存状态；重放阶段（含冷启动与会话闭合历史增量重放）一旦遭遇事实帧损坏或 `Scope`/SHA256 不符，一律 fail-closed 上抛 `ErrArchiveCorrupt`；业务事实一旦经 `AppendCommitted` 成功落盘并完成内存消费者折叠，`SaveCheckpoint` 写失败绝不得伪报为已落盘业务事实提交失败（保留脏标记与诊断待后续重试）；
  - 提供公开黑盒契约测试套件 `durabletest.VerifyFactStore`，作为任何自定义存储适配器的准入验真标准。

#### 3.2 派生检索平面：`memory/search.MemoryIndex`（读写闭环与二次核验水合）

- **开放契约**：提供读写闭环接口 `Index(ctx, scope, fact)`（由提交后观察流增量驱动，内置 `StoreIndex` 经有界异步队列预热向量缓存不阻塞热路径，任意索引错误转 `NoteRecordingLoss` 记损隔离）与 `Search(ctx, authorizedScopes, query)`（仅返回 `(Scope, EventID, Score)` 引用，不持有第二份权威正文）；在 `assembly` 暴露 `WithMemoryIndex`，且内置 `memory/embedder` 统一继承顶层 `decl.Providers` 的端点与密钥声明。
- **内核安全护栏**：对 `Search` 返回的任意候选引用，内核统一经 `HydrateAuthorizedHits` **先强制校验 `hit.Scope` 属于当前调用方静态受权的 `authorizedScopes`**（任何越界引用直接丢弃并记录告警），**再通过受权 `FactReader.Get(hit.Scope, hit.EventID)` 回源水合权威正文**（缺失条目自动过滤；`tool/recall` 对外部插件写入的非 `EventBody` 事实容错跳过，核心事件体损坏仍 fail-closed）。即便外部检索引擎完全漏写多租户过滤，也无法泄露跨 Agent 正文。

#### 3.3 三挂点与受权插件环境平面：`api/plugin`（纯内存折叠、保序观测与受权句柄）

- **开放契约**：
  - 维持 `PreHook[RequestPayload | CallPayload | DeliveryPayload]`、`PostHook[FactObservation | ModelObservation]` 与 `StatefulConsumer` 三挂点体系；
  - 在 `api/plugin.ModuleEnv` 上正式提供由内核按当前 `AgentID` 声明静态焊死白名单的能力句柄与只读配置元信息：`Facts ScopedFactReader`（仅可读 `self + read_namespaces` 精确 `AgentID` 集合，消除哈希分桶碰撞）、`Waker ScopedWaker`（仅可向 `self + deliver_to` 受权目标提交标准输入唤醒走完整 `Loop` 治理与投递链，禁止裸写底层存储）、`Committer ScopedFactCommitter`（按静态授权范围经统一围栏提交模块事实）及 `ContextWindow int`；
  - 在 `api/plugin.Bundle` 上正式提供 `Order int`（稳定阶段排序）、`BackgroundSessions []event.SessionID`（声明模块自持后台会话）与 `Close func(context.Context) error`（停机时由 `Run.Close` 统一在最终 `SaveCheckpoint` 之前执行），全插件平权、零组合根私有后门。
- **内核安全护栏**：
  - **`StatefulConsumer` 纯内存化**：`Apply`、`Snapshot`、`Restore` 严格定义为无写盘句柄的纯内存确定性状态转换，从契约与锁拓扑上根除持 `scopeFence` 反调 `CommitFact` 的死锁可能；
  - **全事实真实序号锁外 `trampoline` 同步保序观测**：包括外部输入、异步任务准入/结算、审批核销与模型输出在内的全部已提交事实，均携带真实分配的 `Seq` 与 `PayloadSHA256`；`FactObserver` 必须在释放 `scopeFence` 互斥锁之后，于当前调用协程内按真实落盘 `Seq` 单调顺序以 `trampoline` 方式同步排空该 Scope 待观测队列（既消除持锁回调重入 `CommitFact` 死锁，又避免后台异步 goroutine 造成 `Invoke` 返回时尚未索引完毕的可见性竞态）；治理窗口预算在同步工具与异步 `task` 准入上对称计量；
  - **前置钩子身份冻结**：`ComposePre` 每步返回后，内核强制核验 `Address`、`AgentID`、`DecisionID`、`CallID`、`ToolName` 等身份主键未被篡改（篡改即 fail-closed 拒绝）。

#### 3.4 工具与委派平面（静态能力边界与 OS 账号隔离）

- **开放契约**：统一支持标准 `CallableTool`、引用计数全锁保护的共享借用 MCP `ToolSet` 与主/子完全同构的执行循环（全路径统一经请求尾部动态组装单一 `RoleSystem`）。
- **内核安全护栏**：
  - **文件与外部执行平面**：卸除 `tool/file` 应用层软链伪沙箱（`resolveCanonicalDepth` / `ErrPathOutsideSandbox`）与废弃的 `agents[*].file.read_roots` 配置；`file.base_dir` 作为统一相对路径基准，未显式配置 `file.base_dir` 的 Agent 严禁挂载任何文件写工具（不回退部署根目录）；物理文件与进程访问隔离归位宿主机 OS 账号（`agents[*].exec.user`），`tool/exec` 按 OS 账号分桶构造 `NewDeferredTmuxExecutorForUser` 并经 `WithRunUser` 静态焊死账号（模型入参不可覆写），账号不可用或受控切换失败一律 fail-closed 拒绝 `ErrExecUserUnavailable`、严禁静默降级；
  - **委派与能力边界**：物理删除 `tool/subagent/agentsfile.go` 及 `call_subagent` 运行期 `agents_file` 动态读盘构造面与路径型指令入参，同时卸除无独立语义支撑的防恶意提权子集校验（`EnforceTargetSubset` / `Err*Escalation`）；保留静态已声明目标白名单（`ErrTargetUnauthorized`）、静动态委托环检测（`ErrDelegationCycle`）、显式空工具列表（`tools: []` 即清零工具）与只读 `mcp_discover` / `read_namespaces` 能力边界。

## Consequences

- **正面**：整块卸除逾两万行自研重型基础设施状态机与伪沙箱（三账本任务邮箱、双文件在线轮转、`rotate.intent`、SLRU/CMS 缓存、在线 RL 换页封存器、应用层软链伪沙箱、组合根模块私有后门），从根源上消除跨锁死锁、状态脑裂与断电恢复脆弱面；四个开放平面既有内置模块零后门平权验证其**有效性**，又有能力句柄、外层护栏包装器与宿主机 OS 账号隔离从结构上保证其**安全性**。
- **代价**：内置默认文件存储与检索不再承担大规模生产数据库与专业向量库职责（超大规模部署须经 `WithFactStore` / `WithMemoryIndex` 接入外部引擎）；进程崩溃重启后在途未结算的进程内异步协程不再尝试自动热续跑，而是诚实结算为 `StatusInterrupted` 并连同已终态未消费任务唤醒父会话；物理文件与进程访问隔离由部署方通过宿主机 OS 账号与 `agents[*].exec.user` 管理；`recall_trace`、`include_parent`、`RotateToHistory`、`ReadSlice`、`rl/sample`、`agents[*].file.read_roots`、`tool/subagent/agentsfile.go`（`agents_file` 动态读盘面）、`EnforceTargetSubset`、顶层 `bench/`、`examples/contract/` 及旧 `runtime/task` 多轮/交接/邮箱内部接口被不可逆物理移除。
- **边界**：ADR-0001..0009 原样保留以供历史溯源；ADR-0006 三挂点核心原则与 ADR-0008 静态不可变装配继续有效，凡 ADR-0008 / ADR-0009 中与本 ADR 冲突的内置重型状态机及接口条款均以本 ADR-0010 为准。
