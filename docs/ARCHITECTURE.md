# tagent 架构总览

本文档描述 tagent 当前主线代码态的极简开放内核架构（由 [ADR-0008](adr/0008-static-assembly-and-uniform-contracts.md)、[ADR-0009](adr/0009-feature-endpoint-and-pure-three-hooks.md) 演进并由 [ADR-0010](adr/0010-minimal-open-kernel.md) 落地收口）：以**启动期单一原子化 `api/config` 静态不可变装配**取代运行期多代热更，在 [ADR-0006](adr/0006-three-hooks-is-the-core-iteration-principle.md) 三挂点之上落地七方法单一 `FactStore` + `GuardFactStore`、`MemoryIndex` + `HydrateAuthorizedHits`、`Session(Source)` 单账本异步 `task`、受权 `ModuleEnv{Facts, Waker, Committer, ContextWindow}`、宿主机 OS 账号隔离与零私有后门。

## 1. 设计总纲

1. **静态装配，进程排空重启换配置**：宿主文档经单一 `api/config` strict 解码一次（已移除 `api/document`），相对路径在加载期一次性锚定到配置文件目录 `baseDir`，启动期构建不可变只读绑定表 `runtime/state.Bindings`；不存在 `(*Host).Reload`、代际状态机或候选期全局污染。配置修改通过进程级优雅排空重启生效。
2. **三挂点唯一轨道与零私有后门（ADR-0006 / ADR-0010）**：所有功能演进收敛于事件生产 $x$、插件管线 $f(x)$ 与事实消费 $g(x)$。未登记旁路账本、特性专属配置节、装配根专属解析与绑定符号均由 `scripts/gates/` 机械拦截；内置 7 个标准模块 100% 经公开 `api/` 契约平权装配。
3. **单一事实因果链、单账本异步 `task` 与静态能力边界**：事实链是唯一持久真相，检查点是纯派生可丢弃缓存；核心异步 `task` 唯一归属 `Session(Source)` 且采用非阻塞两阶段回流；命名空间读取、写工具基目录要求与静态委派白名单/环检测由内核层强制执行，物理文件与进程访问隔离归位宿主机操作系统账号管理（`agents[*].exec.user`）。

## 2. 极简开放内核契约（ADR-0010）

### 2.1 七方法单一 `FactStore`、`GuardFactStore` 与派生检索 `MemoryIndex`（`api/durable`、`memory/`）

`api/durable.FactStore`（`api/durable/fact_store.go`）是全仓唯一的事实与快照同源端口，由 `memory/ledger` 单文件日志实现或经 `assembly.WithFactStore` 注入的外部引擎承接：

- **单一七方法契约**：收敛为 `AppendCommitted(ctx, scope, records...)`、`Get(ctx, scope, id)`、`Scan(ctx, query)`（严格按单调 `Seq` 升序返回）、`ListScopes(ctx context.Context) ([]Scope, error)`、`SaveCheckpoint(ctx, scope, cutSeq, payload)`、`LoadCheckpoint(ctx, scope)` 与 `Close()`；物理移除 `RotateToHistory`、`ReadSlice` 及 `memory/ledger.ScopeLister` 私有类型断言后门。
- **外层安全护栏与准入契约**：全部 `FactStore` 实例统一由内核 `GuardFactStore` 包裹——入站强制 `FactRecord.Validate()` 并计算绑定 `PayloadSHA256`，出站强制校验 `Header.Scope == query.Scope`、单调递增 `Seq` 且正文摘要一致（异常 fail-closed 返回 `ErrArchiveCorrupt`）；公开黑盒测试套件 `durabletest.VerifyFactStore` 作为内置与外部适配器的准入验真标准。
- **单文件诚实日志与坏快照可丢弃重放**：每个 `Scope` 仅维护单一只追加事实日志与同目录原子快照（卸除 `active.log`/`history.log` 在线双文件轮转与 `rotate.intent`）；当 `LoadCheckpoint` 未命中、反序列化/版本校验失败或 `CutSeq > maxFactSeq` 时，丢弃坏快照并退回 `Seq=1` 全链重放重建内存状态；冷启动重放与会话闭合历史增量重放遇到事实帧损坏或 `Scope`/SHA256 不符时一律 fail-closed 上抛 `ErrArchiveCorrupt`；`SaveCheckpoint` 写失败绝不伪报为业务事实提交失败（保留脏标记与诊断待后续重试）。
- **派生检索读写闭环与二次核验水合**（`memory/replay`、`memory/search`、`memory/embedder`）：`memory/replay` 按段龄规则执行有界重折（金样钉在 `golden/runtime/fold_plan_golden.json`）；`memory/search.MemoryIndex` 提供增量 `Index(ctx, scope, fact)` 与仅返回 `(Scope, EventID, Score)` 引用的 `Search(ctx, authorizedScopes, query)`，经 `assembly.WithMemoryIndex` 开放扩展。内置 `StoreIndex` 扫描有界近期窗口并经**有界异步队列**预热按作用域公平淘汰的固定容量向量缓存（不阻塞提交观察流，任意索引失败统一转 `NoteRecordingLoss` 记损隔离）；内核统一通过 `HydrateAuthorizedHits` 先强验 `hit.Scope ∈ authorizedScopes` 再经受权 `FactReader.Get` 回源水合权威正文，`tool/recall` 对外部插件写入的非 `EventBody` 事实容错跳过（核心事件体损坏仍 fail-closed）；`memory/embedder` 统一继承顶层 `decl.Providers` 的端点与密钥声明。

### 2.2 同构三挂点管线、受权 `ModuleEnv` 与薄流式 `features/rl`（`api/plugin`、`features/rl`）

`api/plugin/hooks.go`、`material.go` 与 `module.go` 将前置拦截、后置观察与裁决合成统一到泛型签名与全序格：

```go
type PreHook[T any] func(ctx context.Context, in T) (T, Verdict, error)
type PostHook[T any] func(ctx context.Context, fact T) error
```

- **全序格 `Verdict` 与身份主键冻结**：`{Allow < Hold < Deny}` 构成顺序无关的全序格；`ComposePre` 每步返回后由内核强制核验 `Address`、`AgentID`、`DecisionID`、`CallID`、`ToolName` 等身份主键未被篡改（篡改即 fail-closed 拒绝）。单工具与请求级 `Hold` 经 `Host.Approvals()` 会话级账本建单并单次核销。
- **受权 `ModuleEnv`、`Bundle` 统一协议与零私有后门**：`api/plugin.ModuleEnv` 正式提供内核按当前 `AgentID` 静态焊死白名单的能力句柄 `Facts ScopedFactReader`（`self + read_namespaces` 精确集合）、`Waker ScopedWaker`（仅可向 `self + deliver_to` 提交标准输入唤醒走完整 `Loop`）、`Committer ScopedFactCommitter`（按静态授权范围经统一围栏提交事实）与 `ContextWindow int`；`api/plugin.Bundle` 统一提供 `Bundle.Order`（稳定阶段排序）、`Bundle.BackgroundSessions`（声明后台会话）与 `Bundle.Close`（停机前统一关闭）。内置 7 个标准模块全部经公开契约平权装配，物理清零组合根模块专属后门。
- **核心载荷与薄流式 `features/rl`**：`RequestHook`、`CallHook`（`governance` 只读查额配合 `StatefulConsumer.Apply` 对称计量同步工具与异步 `task` 准入）、`DeliveryHook`、`FactObserver` 与 `ModelObserver` 维持单通道观测；`features/rl` 收敛为三挂点薄流式单 JSONL `Sink` 发射器（物理移除在线 `swap` 换页、`gen-NNNNNN` 目录状态机、`seal.json` 在线校验器与 `features/rl/sample`）；可选模块经 `Bundle.Diagnostics` 汇总至 `Run.Diagnostics(ctx, filter)` 通用 `Modules` 表。

### 2.3 `Session(Source)` 单账本异步 `task`、锁外 `trampoline` 排空与单次核销审批（`runtime/checkpoint`、`runtime/task`）

`api/plugin.StatefulConsumer` 严格定义为无写盘句柄的纯内存确定性状态转换（`Name`、`Apply`、`Snapshot`、`Restore`），由 `runtime/checkpoint.Consumer` 统一编排：

- **核心异步 `task` 单账本与两阶段回流闭环**：物理裁除 `DurableCommit` 与 `Mailbox` 第二、第三账本及跨 `Scope` 反向索引，收敛为唯一归属发起会话 `Session(Source)` 的单一 `StatefulConsumer`，仅围绕 `TaskAdmitted -> TaskSettled -> TaskConsumed` 三类链上事实运转；非阻塞委派完成后，父会话严格按两阶段回流——先幂等落盘 `TypeFeedback` 反馈并完成父回合输出落盘，成功后再提交 `TaskConsumed` 核销（前阶段失败保留未消费态以供重试）；进程冷启动恢复时，内核对已 `TaskAdmitted` 未 `TaskSettled` 的在途任务补写 `TaskSettled(StatusInterrupted)`，并**同时唤醒中断任务与重启前已终态未消费（`PendingReflow`）任务的源会话**。
- **受围栏提交与锁外同协程 `trampoline` 同步排空**：同一 `Scope` 写围栏内原子执行 `FactStore.AppendCommitted -> ApplyFact -> 推进水位与脏 Scope 集`；`FactObserver` 必须在释放 `scopeFence` 互斥锁之后，于当前调用协程内按真实落盘 `Seq` 单调顺序以 `trampoline` 方式同步排空该 `Scope` 待观测队列（既消除持锁回调重入 `CommitFact` 死锁，又避免后台异步 goroutine 造成 `Invoke` 返回时尚未索引完毕的可见性竞态）。
- **单作用域单次核销审批与统一停机收口**：`ApprovalManager`（经 `Host.Approvals()` / `Run.Approvals()` 唯一暴露，并向宿主提供事件驱动 `OnPending` 回调）将审批事实归位 `durable.Session(addr)`，批准单单次核销（`ApprovalConsumed` 上链防重放）且拒绝单/逾期批准单受 TTL 失效约束；`Run.Close` / `Host.Close` 在 `CloseRequest` 预算内停止后台协程并排空子任务，再以独立有界 `cleanupCtx` **先统一执行全部插件 `Bundle.Close`（前置于最终检查点）**，随后零吞错落盘最终 `SaveCheckpoint` 并依次关闭 `exec` 管理器、索引、MCP 与存储句柄。

### 2.4 原子化全可选 `api/config` 与 `Module` 注册表（`api/config`、`api/plugin`、`assembly/modules.go`）

- **单一真源声明形态**（`api/config/{config,decode,plugin_mount}.go`）：
  - 工具引用支持裸宿主工具名（如 `- read_file`、`- exec`）与委派简写（`- { agent: <id>, description_file: ..., event_params: ... }`）；
  - 提示词与描述支持 `builtin:<name>` 内建嵌入模板（真源 `resources/prompts/`），加载期校验声明提示词文件与 `skill_dirs` 存在可读；
  - `memory/embedder` 统一继承顶层 `decl.Providers` 的端点与密钥声明；
  - 顶层与 agent 级 `plugins:` 经 `MergePluginMounts` 消减（顶层 `-compress` 不会被正数 `context_window` 强行加回）；顶层 `compress_threshold` / `keep_recent_tasks` 收拢至 `compress` 插件 `with` 参数；
  - `file.base_dir` 为文件工具统一相对路径基准（未显式声明时严禁挂载文件写工具）；`agents[*].exec.user` 原生声明外部命令所属宿主机 OS 账号（不做应用层文件/进程伪沙箱）。
- **模块注册表与作用域隔离**（`api/plugin/module.go`、`assembly/modules.go`）：七个标准模块（`delivery`、`compress`、`approval`、`governance`、`meditation`、`telemetry`、`rl`）统一经 `Registry.BuildAll` 单次构建，仅消费公开 `ModuleEnv{Facts, Waker, Committer, ContextWindow}` 与 `plugins[].with` 参数；`compress` 仅挂载请求边界纯函数 `PreHook` 按段龄确定性折叠上下文（无多余消费者，不向链上回写派生摘要）；`meditation` 经 `ModuleEnv.Committer` 与 `ScopedWaker` 落盘链上反思事实并将非空反思结论受权投递至 `deliver_to` 目标会话。

## 3. 同构执行核与工具面（`runtime/agent`、`tool/`）

- **主/子 Agent 纯粹单轮同构执行与单链读取面 `ChainFace`**：`runtime/agent/loop.go` 将全序格治理裁决、`FailClosed` 工具结果事实落盘、多帧流式 `Delta` 增量聚合、真实 `Seq` 保序 `FactObserver` 观测与单点 `RoleSystem` 组装内聚在内核 `Loop` 中，并通过单一会话事实链面 `ChainFace`（`SessionFacts` 配合可选点查 `SessionFact` / `SessionFactHeader`）读取闭合历史与因果元数据，且 `tool/subagent -> features/rl` 显式禁止。
- **共享 MCP 借用、静态能力边界与 OS 账号隔离**：`borrowedToolSet` 经 `ServerRegistry.Borrow` 持有共享 MCP 引用计数并在关闭时归还；未显式配置 `file.base_dir` 的 Agent 严禁挂载任何文件写工具，物理文件与进程访问隔离归位宿主机 OS 账号（`agents[*].exec.user`）；`tool/subagent` 物理移除 `agentsfile.go` 及 `agents_file` 动态读盘面，保留静态已声明目标白名单（`ErrTargetUnauthorized`）、静动态委托环检测（`ErrDelegationCycle`）、显式空工具（`tools: []`）与只读 `mcp_discover` / `read_namespaces` 能力边界。
- **实例绑定技能账本**：`runtime/state.SkillLedger`（`runtime/state/skills.go`）挂载在不可变 `Bindings` 实例上，通过上下文 `WithSkillLedger` 按会话地址记录已加载技能，彻底消除进程级全局可变映射。
- **工具包职责**：
  - `tool/exec`：受控命令执行与 `tmux` 异步会话生命周期（预设暴露 `exec_run`、`exec_release`），按 `agents[*].exec.user` 宿主机 OS 账号分桶构造 `NewDeferredTmuxExecutorForUser` 并经 `WithRunUser` 静态焊死账号（切换失败 fail-closed 返回 `ErrExecUserUnavailable`，严禁静默降级）。
  - `tool/file`：读写、列举、搜索与替换 7 件文件工具，以 `file.base_dir` 为相对路径基准（未声明 `base_dir` 禁挂写工具），不做应用层路径伪沙箱，物理访问边界归宿主机 OS 账号管理。
  - `tool/knowledge`：纯技能工具面（`skill_search`、`skill_load`）；文件读写统一归属 `tool/file`。
  - `tool/mcp`：MCP 惰性注册、只读发现（`mcp_discover`）与受权调用（`mcp_call`）桥接。
  - `tool/recall`：基于 `MemoryIndex` 与 `HydrateAuthorizedHits` 二次核验水合的受权零侧信道记忆召回三工具（`recall_query`、`recall_get`、`recall_recent`），对外部非 `EventBody` 插件事实容错跳过。
  - `tool/spec`：规格与工作计划管理工具（按 ADR-0008 保留）。
  - `tool/subagent`：基于静态已声明目标白名单（`ErrTargetUnauthorized`）与静动态委托环检测（`ErrDelegationCycle`）的非阻塞子 Agent 委派器（已裁除 `agents_file` 动态读盘面）。

## 4. 极薄静态组合根与三 Go Module 拓扑

```
examples/cli-host  (独立 go.mod) ──┐
examples/wechat-bot (独立 go.mod) ─┼──► assembly (静态组合根: Boot / Assemble / Run / Diagnostics)
cli (宿主命令壳) ───────────────────┘       │
                                           ├──► runtime/{agent,checkpoint,compress,delivery,query,state,task}
                                           ├──► features/{evolution/{governance,meditation},telemetry,rl}
                                           ├──► tool/{exec,file,knowledge,mcp,recall,spec,subagent}
                                           ├──► memory/{ledger,replay,search,embedder}
                                           ├──► resources/prompts (嵌入 builtin:<name> 模板叶包)
                                           └──► api/{config,durable,event,model,plugin,view}
```

- **单向无环 DAG**：全部一方产品包及其允许依赖边显式登记在 `golden/runtime/architecture.json`，由 `scripts/gates/check_runtime_architecture.py` 在每次 Lint 与 CI 中机械核验，禁止通配符豁免。
- **组合根边界**：`assembly/` 仅含极薄静态装配文件（`host.go`、`host_document.go`、`run.go`、`wiring.go`、`modules.go`、`tools.go`、`diagnostics.go`），仅负责规范化路径锚定、开放端口注入（`WithFactStore` / `WithMemoryIndex` / `WithModules` 等）与模块注册表装配，零模块专属私有注入与绑定后门。
- **三个独立 Go Module 与极简薄宿主**：根模块 `.` 与两个宿主示例 `examples/cli-host`、`examples/wechat-bot` 各自维护独立 `go.mod`（通过 `replace` 指向主仓），不将宿主传输依赖引入核心框架；其中 `examples/wechat-bot` 作为极简薄宿主直接托管于 `assembly.Boot`（无自建内部收件箱与 100ms 轮询状态机，审批通知经 `ApprovalManager.OnPending` 事件驱动非阻塞推送）。构建、静态检查与竞态测试显式覆盖全部三个模块。

## 5. 架构裁决索引

长期架构决策保存在 `docs/adr/`，历史 ADR 原样保留并以状态声明取代关系：

| ADR | 主题 | 状态 |
|---|---|---|
| [0001](adr/0001-dev-reverse-sync.md) | `dev` 分支反向同步纪律 | accepted |
| [0002](adr/0002-delivery-obligations-as-chain-facts.md) | 交付义务作为链上事实 | accepted |
| [0003](adr/0003-meditation-trigger-is-a-state-machine.md) | 冥想触发是状态机 | accepted |
| [0004](adr/0004-feature-mounting-is-a-plugin-registry.md) | 特性挂载是插件注册表 | accepted（ADR-0008 恢复其启动期静态语义） |
| [0005](adr/0005-reflection-subject-is-the-host-itself.md) | 反思对象是宿主自身 | accepted |
| [0006](adr/0006-three-hooks-is-the-core-iteration-principle.md) | 三挂点是核心迭代原则 | accepted |
| [0007](adr/0007-generation-scoped-runtime-plugin-lifecycle.md) | 运行期代际插件生命周期 | **superseded by ADR-0008** |
| [0008](adr/0008-static-assembly-and-uniform-contracts.md) | 静态装配与统一度量衡契约 | accepted |
| [0009](adr/0009-feature-endpoint-and-pure-three-hooks.md) | 特性终点收敛与纯三挂点闭合 | accepted（附 atomic-config-and-dataflow-closure 修订节；冲突内置重型状态机条款已由 ADR-0010 取代） |
| [0010](adr/0010-minimal-open-kernel.md) | 极简开放内核与有所接受的能力护栏 | accepted（当前代码态） |
