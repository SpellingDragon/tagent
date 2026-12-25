# tagent 架构总览

本文档描述 tagent 当前主线的极简开放内核架构（以 [ADR-0006](adr/0006-three-hooks-is-the-core-iteration-principle.md)、[ADR-0008](adr/0008-static-assembly-and-uniform-contracts.md)、[ADR-0009](adr/0009-feature-endpoint-and-pure-three-hooks.md) 与 [ADR-0010](adr/0010-minimal-open-kernel.md) 为准绳）：内核聚焦于**不可变静态装配、单一受护栏事实账本、三挂点同构管线与单账本异步任务闭环**，对外通过平权端口开放存储、索引与插件扩展，并将文件与进程物理访问隔离归位宿主机操作系统账号。

## 1. 核心设计原则

1. **小而精美的静态内核**：配置经 `api/config` 在启动期 strict 解码一次，所有相对路径一次性锚定到配置目录 `baseDir`，生成不可变绑定表 `runtime/state.Bindings`；运行期不保留热重载或代际切换状态机，配置变更通过进程优雅排空重启生效。
2. **三挂点唯一扩展轨道（ADR-0006）**：全部特性收敛于事件生产 $x$、前置/后置钩子管线 $f(x)$ 与确定性事实消费 $g(x)$。`runtime/` 不含具体业务特性分支，`assembly/` 不为内置模块开设私有注入后门；内置 7 个标准模块与外部模块完全通过同一公开 `api/plugin` 契约平权挂载。
3. **单一事实真相与可丢弃派生投影**：作用域事实链是唯一持久权威真相；检查点快照、会话历史缓存与向量索引均为纯派生投影，损坏或失配时可随时从事实链 `Seq=1` 确定性重放重建，而事实帧本身损坏一律 fail-closed 拒读上抛。
4. **有所接受，物理隔离归位操作系统（ADR-0010）**：不在应用层构造路径字符串伪沙箱或环境模拟层；内核负责强制执行命名空间读授权、未声明 `file.base_dir` 禁挂写工具、静态子代理白名单与跨账号委派封堵，真实文件系统与进程权限边界交由宿主机 OS 账号（`agents[*].exec.user`）与系统服务单元强制隔离。

## 2. 模块拓扑与包依赖边界

仓库由三个独立 Go Module 组成，单向无环依赖关系登记于 `golden/runtime/architecture.json` 并由 `check_runtime_architecture.py` 机械守护：

```text
examples/cli-host   (独立 go.mod) ──┐
examples/wechat-bot (独立 go.mod) ──┼──► assembly (静态组合根: Boot / Assemble / Host / Run / Diagnostics)
cli (可选命令与鉴权诊断壳) ─────────┘       │
                                            ├──► runtime/{agent,checkpoint,compress,delivery,query,state,task}
                                            ├──► features/{evolution/{governance,meditation},telemetry,rl}
                                            ├──► tool/{exec,file,knowledge,mcp,recall,spec,subagent}
                                            ├──► memory/{ledger,replay,search,embedder}
                                            ├──► resources/prompts (builtin:<name> 嵌入提示词模板)
                                            └──► api/{config,durable,event,model,plugin,view} (零反向运行时依赖)
```

- **`api/` 纯契约层**：仅依赖标准库与底层模型消息结构，不反向依赖 `runtime/`、`assembly/`、`memory/`、`features/` 或 `tool/`。
- **`assembly/` 极薄静态组合根**：仅含 `host.go`、`host_document.go`、`run.go`、`wiring.go`、`modules.go`、`tools.go`、`diagnostics.go` 七个文件，负责配置归一化、开放端口注入（`WithFactStore`、`WithStorage`、`WithMemoryIndex`、`WithEmbedder`、`WithModules`、`WithSender`）、模块注册表构建与生命周期编排。

## 3. 持久事实底座与派生检索（`api/durable`、`memory/`）

### 3.1 七方法 `FactStore`、`GuardFactStore` 与幂等冲突契约

`api/durable.FactStore` 是全仓唯一的持久事实与检查点端口：

- **七方法统一接口**：`AppendCommitted(ctx, scope, records...)`、`Get(ctx, scope, id)`、`Scan(ctx, query)`（严格按单调 `Seq` 升序返回，支持 `HeadersOnly`、`Types`、时间窗与分页）、`ListScopes(ctx)`、`SaveCheckpoint(ctx, scope, cutSeq, payload)`、`LoadCheckpoint(ctx, scope)` 与 `Close()`。
- **`GuardFactStore` 边界护栏**：所有内置与外部 `FactStore` 实例统一经 `GuardFactStore` 包裹——入站执行 `FactRecord.Validate()`、防御性深拷贝与 SHA-256 摘要绑定；出站核验 `Header.Scope` 一致性、`Seq` 严格单调递增与正文 SHA-256 完整性，违例立即返回 `durable.ErrArchiveCorrupt`。外部存储适配器以公开黑盒套件 `durabletest.VerifyFactStore` 作为准入验真标准。
- **`memory/ledger` 单层帧日志实现**：`StorageJournal` 按作用域目录（`framework/` 与大小写安全编码的 `sessions/<agent>/<session>/`）各维护单一只追加帧日志 `active.log`（帧级 CRC32C + `PayloadSHA256`）与同目录原子快照 `checkpoint.json`，并以作用域分片读写锁支持并发访问。重复提交同一 `ID` 时，`sameFactIdentityHeader` 全量比对 `BodyLen`、`PayloadSHA256`、`Type`、`Summary`、`CausationID`、`CorrelationID` 与 `Meta`：完全一致则幂等返回原记录（`Fresh: false`），任一身份头字段或正文不同则原子拒绝并返回 `durable.ErrConflict`。

### 3.2 段龄折叠与二次核验水合检索

- **段龄确定性折叠（`memory/replay`）**：按段龄规则将历史交互折叠为有界投影摘要与近期原文（规则与金样固定于 `golden/runtime/fold_contract.json` 与 `fold_plan_golden.json`）。
- **派生检索与 fail-closed 解码（`memory/search`、`tool/recall`）**：`MemoryIndex` 暴露增量预热 `Index(ctx, scope, fact)` 与仅返回 `(Scope, EventID, Score)` 引用的 `Search(ctx, authorizedScopes, query)`。内置 `StoreIndex` 对每个受权作用域扫描最近窗口（默认 256 条），通过有界异步队列预热跨作用域公平淘汰的向量缓存（默认容量 1024，嵌入错误转 `NoteRecordingLoss` 记损而不阻塞主链路）。扫描候选与 `tool/recall` 共享一致解码护栏：自定义非 `EventBody` 插件事实容错跳过，而核心事件帧若内部 `EventBody` JSON 损坏或 `body.Key` / `body.Owner` 与帧头失配则立即逐出缓存并 fail-closed 返回错误。
- **二次核验水合（`HydrateAuthorizedHits`）**：所有索引命中必须经 `HydrateAuthorizedHits` 先校验 `hit.Scope` 属于调用方静态授权集合，再通过 `FactPointReader.Get` 回源读取权威记录并核对 `Header.Scope` 与 `Header.ID`，彻底阻断跨命名空间侧信道泄漏。

## 4. 三挂点管线与受权平权模块（`api/plugin`、`assembly/modules.go`、`features/`）

### 4.1 全序格裁决与钩子隔离

```go
type PreHook[T any] func(ctx context.Context, in T) (T, Verdict, error)
type PostHook[T any] func(ctx context.Context, fact T) error
```

- **顺序无关全序格**：`Verdict` 满足 `{Allow < Hold < Deny}` 全序合成。
- **深拷贝、主键冻结与 `Hold` 锁定**：`ComposePre` 在调用每个前置钩子前对载荷（含消息、工具调用参数与嵌套元数据）执行全结构深拷贝；每步返回后核验 `Address`、`AgentID`、`DecisionID`、`CallID`、`ToolName` 等身份主键未被篡改（篡改即 fail-closed 拒绝）；一旦某钩子返回 `VerdictHold`，立即冻结该步输出快照，后续钩子仅可升级为 `VerdictDeny` 而无法覆写挂起载荷。

### 4.2 按挂载隔离的 `ModuleEnv` 与双向事实护栏

每个模块挂载在 `Build(ctx, env, params)` 时仅接收按当前 `AgentID` 与挂载身份静态焊死权限的 `ModuleEnv`：

- **`Facts ScopedFactReader`**：仅可读 `self + read_namespaces` 授权范围内的会话事实。
- **`Waker ScopedWaker`**：仅可向 `self + deliver_to` 授权目标提交标准输入唤醒，统一进入完整决策 `Loop`，并在停机内部排空完成后自动关闭。
- **`Committer ScopedFactCommitter`**：第三方模块仅可向授权会话写入自定义非保留 `fact.Type`（禁止写入 `Framework()` 作用域，禁止冒用内核保留事件类型及 `tagent.` / `delivery.` / `compress.` / `checkpoint.` / `attention.` / `final_round.` 前缀）；回放侧 `eventOfRecord` 同时强验 `isCoreKernelEventType(rec.Header.Type)` 与 `body.Type == rec.Header.Type`，双向封死借自定义头类型注入伪造对话消息的路径。
- **`Bundle` 生命周期**：支持 `Order` 稳定排序、`BackgroundSessions` 后台会话登记、`Diagnostics` 只读自报（汇总至 `Run.Diagnostics` 的 `Modules` 表）与停机前置 `Close`。

### 4.3 七个标准平权模块

| 模块名 | 核心职责与挂点形态 |
|---|---|
| `delivery` | 出站消息义务账本（`StatefulConsumer` + `DeliveryHook` + 定时重试），将待发、挂起审批与送达回执建模为链上结算事实 |
| `compress` | 请求边界纯函数 `RequestHook`，依据 `ModuleEnv.ContextWindow` 与 `with.{compress_threshold,keep_recent_tasks}` 按段龄确定性折叠上下文，不向链上回写派生摘要 |
| `approval` | 会话级与框架级审批账本（`StatefulConsumer` + `Host.Approvals()`），支持 `OnPending` 事件驱动回调、批准单 `ApprovalConsumed` 单次核销防重放与 TTL 过期失效 |
| `governance` | 请求与调用治理（`RequestHook` + `CallHook` + `StatefulConsumer`），对称计量同步工具与异步委派风险预算，支持频率限制与高风险自动升级挂起 |
| `meditation` | 链上触发状态机与后台自省调度，仅消费 `ModuleEnv.Facts` 与 `ScopedWaker` 观测受权会话、唤醒专属 `reflection` 会话并将非空结论受权投递至 `deliver_to` |
| `telemetry` | `FactObserver` + `ModelObserver` 单通道观测，直接对接全局 OpenTelemetry TracerProvider / MeterProvider 输出 span 与指标 |
| `rl` | 三挂点薄流式轨迹采集器，将尝试、工具动作与回执直接追加写入单一 JSONL `Sink` |

## 5. 检查点围栏、单账本异步任务与两阶段停机（`runtime/`、`assembly/`）

- **围栏折叠与锁外同协程 `trampoline`（`runtime/checkpoint`）**：`Consumer.CommitFact` 在单 `Scope` 互斥围栏内执行 `AppendCommitted -> Apply -> 推进水位与脏集合`；若某 `StatefulConsumer.Apply` 瞬态失败，下次提交或重试前通过 `loadPendingTailLocked` 自动补齐未折叠尾巴并以单调 `observedSeq` 保证观察不重不漏；跨协程争用前通过等待图环检测（`wouldWaitCycleLocked`）阻断同域重入自死锁；全部 `FactObserver` 在释放 `scopeFence` 后于当前调用协程内以 `trampoline` 同步按 `Seq` 顺序排空。`LoadCheckpoint` 遇未命中、载荷损坏或 `CutSeq > maxFactSeq` 时自动丢弃快照并回退 `Seq=1` 全链重放；`SaveCheckpoint` 失败仅保留脏标记待重试，不伪报已提交事实失败。
- **`Session(Source)` 单账本异步 `task` 与两阶段回流（`runtime/task`、`runtime/agent`）**：异步子代理委派全部记录在发起会话 `Session(Source)` 的单一 `StatefulConsumer` 上，仅围绕 `TaskAdmitted -> TaskSettled -> TaskConsumed` 三类链上事实流转。子任务终态到达后，父会话先幂等落盘 `TypeFeedback` 与本轮 `TypeAgentOutput`，成功后再提交 `TaskConsumed` 核销（前序失败保留 `PendingReflow` 供下次唤醒幂等重试）；混合输入段中途失败时仅闭合已消费用户消息，重放历史自动剥离未配对孤儿 `TypeThinkingPlan` 工具调用。冷启动恢复时，内核对未结算任务补写 `TaskSettled(StatusInterrupted)`，并同时唤醒中断任务与 `PendingReflow` 的源会话。
- **增量历史锚点与两阶段优雅停机（`assembly`）**：`SessionFactsSince` 与 `replayClosedHistory` 采用双偏移锚点增量扫描（兼容尾部非事件事实并在存储损坏时 fail-closed）。`Run.Close` 分两阶段执行：第一阶段置 `closing = true` 拒收外部新 `Invoke`，同时保持内部回流唤醒开放，在截止预算内排空投递重试、`waitTaskDrain`（含未决任务与 `PendingReflow`）、子代理关闭器与常驻消费协程（超时转 `CloseCut` 时对取消的消费协程与投递重试协程执行 250ms 有界收束等待）；第二阶段置 `internalClosed = true` 封死内部唤醒，以独立有界 `cleanupCtx` **先执行全部模块 `Bundle.Close`**，再零吞错刷盘最终 `CheckpointScope`，最后依次关闭 `exec` 管理器、文件句柄、索引、MCP 注册表与底层 `FactStore`。

## 6. 同构执行核、工具面与 OS 账号隔离（`api/config`、`tool/`）

- **配置归一与资源借用**：`api/config` 支持全局默认 `provider`/`model` 继承、`memory/embedder` 复用顶层 `providers` 声明、裸工具名与 `{ agent: <id>, description_file: ..., event_params: ... }` 委派简写、`builtin:<name>` 嵌入模板与 `MergePluginMounts` 插件消减（正数 `context_window` 默认挂载 `compress`，显式 `-compress` 继承禁用）。MCP 连接经 `ServerRegistry.Borrow` 引用计数安全借用；已加载技能记录于绑定实例的 `state.SkillLedger`，无进程级全局可变态。
- **工具包边界**：
  - `tool/subagent`：基于静态已声明目标白名单（`ErrTargetUnauthorized`）与静动态委托环检测（`ErrDelegationCycle`）的非阻塞委派器；显式 `tools: []` 时彻底清零工具、MCP、Skills 与绑定面；`handoff.refs` 严格按发起方 `callerID` 的 `read_namespaces` 授权水合；严禁跨不同 `exec.user` 经动态 `call_subagent` 或静态委派越权逃逸。
  - `tool/file`：读写、列举、搜索与替换 7 件文件工具，相对路径统一锚定 `file.base_dir`；未显式声明 `file.base_dir` 的 Agent 严禁挂载任何文件写工具。
  - `tool/exec`：`exec_run` / `exec_release` 托管 `tmux` 异步执行会话，按 `agents[*].exec.user` 分桶构造执行器并经 `WithRunUser` 静态焊死宿主机 OS 账号（root 下走 `SysProcAttr.Credential` 降权，非 root 下走清洗环境的 `sudo -n -H -u`；账号不可用或切换失败一律 fail-closed 返回 `ErrExecUserUnavailable`）。
  - `tool/knowledge`：只读技能发现与装载（`skill_search`、`skill_load`）。
  - `tool/mcp`：惰性连接、只读元数据发现（`mcp_discover`）与受权外部工具调用（`mcp_call`）。
  - `tool/recall`：受权零侧信道记忆检索三工具（`recall_query`、`recall_get`、`recall_recent`）。
  - `tool/spec`：工作计划与规格管理工具。

## 7. 架构裁决索引

历史 ADR 原样保留于 `docs/adr/`，演进取代关系如下：

| ADR | 主题 | 状态 |
|---|---|---|
| [0001](adr/0001-dev-reverse-sync.md) | `dev` 分支反向同步纪律 | accepted |
| [0002](adr/0002-delivery-obligations-as-chain-facts.md) | 交付义务作为链上事实 | accepted |
| [0003](adr/0003-meditation-trigger-is-a-state-machine.md) | 冥想触发是状态机 | accepted |
| [0004](adr/0004-feature-mounting-is-a-plugin-registry.md) | 特性挂载是插件注册表 | accepted（ADR-0008 恢复启动期静态语义） |
| [0005](adr/0005-reflection-subject-is-the-host-itself.md) | 反思对象是宿主自身 | accepted |
| [0006](adr/0006-three-hooks-is-the-core-iteration-principle.md) | 三挂点是核心迭代原则 | accepted |
| [0007](adr/0007-generation-scoped-runtime-plugin-lifecycle.md) | 运行期代际插件生命周期 | superseded by ADR-0008 |
| [0008](adr/0008-static-assembly-and-uniform-contracts.md) | 静态装配与统一度量衡契约 | accepted |
| [0009](adr/0009-feature-endpoint-and-pure-three-hooks.md) | 特性终点收敛与纯三挂点闭合 | accepted（重型内置状态机条款由 ADR-0010 取代） |
| [0010](adr/0010-minimal-open-kernel.md) | 极简开放内核与有所接受的能力护栏 | accepted（当前主线基线） |
