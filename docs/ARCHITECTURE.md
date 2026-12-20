# tagent 架构总览

本文档描述 tagent 在 [ADR-0008](adr/0008-static-assembly-and-uniform-contracts.md)、[ADR-0009](adr/0009-feature-endpoint-and-pure-three-hooks.md) 与原子化配置/数据流闭环之后的现行架构：以**启动期单一原子化 `api/config` 静态不可变装配**取代运行期多代热更，在 [ADR-0006](adr/0006-three-hooks-is-the-core-iteration-principle.md) 三挂点之上确立四大统一度量衡契约、受围栏单一提交口、`{Allow < Hold < Deny}` 全序格裁决与共享 MCP 借用语义。

## 1. 设计总纲

1. **静态装配，进程排空重启换配置**：宿主文档经单一 `api/config` strict 解码一次（已移除 `api/document`），相对路径在加载期一次性锚定到配置文件目录 `baseDir`，启动期构建不可变只读绑定表 `runtime/state.Bindings`；不存在 `(*Host).Reload`、代际状态机或候选期全局污染。配置修改通过进程级优雅排空重启生效。
2. **三挂点唯一轨道（ADR-0006）**：所有功能演进收敛于事件生产 $x$、插件管线 $f(x)$ 与事实消费 $g(x)$。未登记旁路账本、特性专属配置节、装配根专属解析符号均由 `scripts/gates/` 机械拦截。
3. **内外平权**：核心消费者（`delivery`、`compress`、`approval`）与可选特性（`governance`、`meditation`、`telemetry`、`rl`）全部实现同一公开 `api/plugin.Module` 契约，经 `plugins:` 声明与统一注册表参数化装配。

## 2. 四大统一度量衡契约

### 2.1 6 角色单层 `FactStore`（`api/durable`、`memory/ledger`）

`api/durable.FactStore`（`api/durable/fact_store.go`）是全仓唯一的持久化真相接口，由 `memory/ledger` 单层帧日志（`memory/ledger/factstore.go`）与内存实现（`memory/ledger/memory_factstore.go`）承接：

- **作用域隔离**：每个 `durable.Scope`（`Session(addr)` 或 `Framework()`）独占目录 `sessions/<agent>/<session>/active.log`（及只追加的 `history.log`），不再存在多层段仓、双写镜像或 `kvOriginalStore` 多键套娃。
- **6 项生产角色**：事实写入与追加（`AppendCommitted` 返回已分配 `FactHeader{Seq, PayloadSHA256}`，消除 `Append+Get` 双倍 I/O）、按作用域与前缀范围扫描、按身份精确读取、按顺序号/边界轮转归档、显式 `Sync` 与全局根写锁、以及面向检视/检索的只读读取面。
- **诚实持久、轮转自愈与损坏拒绝**：写入路径全目录树 `fsync`；每条记录带 CRC32C 与 `PayloadSHA256` 校验；`HeadersOnly` 与 `ReadSlice` 均强制整帧校验，损坏必返回具名错误 `ErrArchiveCorrupt`；`RotateToHistory` 借轻量 `rotate.intent` 清单保障追加 `history.log` 半帧断电重启 $O(1)$ 截断自愈，无 `rotate.intent` 时 `history.log` 禁止任何静默尾截断；冷启动按需惰性加载 `history.log`，冷休眠 `Scope` 索引有界驻留。
- **检索与重折**（`memory/replay`、`memory/search`、`memory/embedder`）：`memory/replay` 按段龄规则执行有界重折（金样钉在 `golden/runtime/fold_plan_golden.json`）；`memory/search.StoreSearcher` 对单层帧日志单遍解码，维护基于 4-bit Count-Min Sketch 频率素描准入与冷 `protected` 降级淘汰的双段 SLRU 向量缓存并随翻页扩展双腿 TopK；`memory/embedder` 按 `memory.engine.embedding` 声明在启动期校验密钥与维度并构造向量引擎。

### 2.2 同构三挂点管线、全序格裁决与 `ModelObserver`（`api/plugin`）

`api/plugin/hooks.go`、`material.go` 与 `module.go` 将前置拦截、后置观察与裁决合成统一到泛型签名与全序格：

```go
type PreHook[T any] func(ctx context.Context, in T) (T, Verdict, error)
type PostHook[T any] func(ctx context.Context, fact T) error
```

- **全序格 `Verdict`**：`{Allow < Hold < Deny}` 构成顺序无关的全序格；`ComposePre` 按全序格聚合各钩子裁决（任一 `Hold` 或 `Deny` 按格序胜出，不依赖挂载顺序，无 `MetaHold*` 私有协议字段）。单工具与请求级 `Hold` 通过 `Host.Approvals()` 会话级唯一账本建单，单工具 `Hold` 立即以挂起回执结束当次调用，待批准后重入执行并原子核销为 `ApprovalConsumed`；`fuse` 批量风暴熔断按唯一 `batch.id` 与每 Agent `SetAgentFuseLimits` 建批次单并在有效期内挂起等待裁决。
- **核心载荷与单通道消费**：`RequestHook = PreHook[RequestPayload]`（模型请求前）、`CallHook = PreHook[CallPayload]`（工具调用前治理/审批，`governance` 以 `PreCall` 只读查额配合 `StatefulConsumer.Apply` 事件折叠对称扣减窗口预算）、`DeliveryHook = PreHook[DeliveryPayload]`（出站交付前）、`FactObserver = PostHook[FactObservation]`（事实提交后携带真实 `Seq` 锁外单次规范观测）以及 `ModelObserver`（供 `rl` 排他锁下 `gen-NNNNNN/` 运行世代子目录隔离录制与 `telemetry` 观测模型响应）。
- **统一管线与可选诊断**：`api/plugin.Flow` 由 `NewFlow(bundles...)` 一次性装配并负责按序 `Close`；可选模块经 `Bundle.Diagnostics` 自报只读读数并汇总至 `assembly.DiagnosticReport.Modules` 通用映射；`Run.Diagnostics(ctx, filter)` 为双参只读签名（已移除 `DiagnosticSwitches`）。

### 2.3 受围栏单一提交口、全局单向锁序与单次核销审批（`runtime/checkpoint`、`runtime/task/approval`）

`api/plugin.StatefulConsumer` 定义统一有状态消费者接口（`Name`、`Apply`、`Snapshot`、`Restore`），由 `runtime/checkpoint.Consumer`（`runtime/checkpoint/quiet.go`）统一编排：

- **统一受围栏提交口与单向锁序**：确立 `checkpoint.scopeFence -> 业务 mu` 全局单向锁序（`MemoryRegistry` 与 `MemoryStore` 采用短锁预占位、锁外 `CommitFact`、失败回滚，彻底消除跨 goroutine AB-BA 死锁）；在同一 `Scope` 写围栏内原子完成 `FactStore.AppendCommitted -> ApplyFact -> 推进水位与脏 Scope 集`（达门槛自动拍快照并触发 `RotateToHistory`），并在锁外对新帧单次触发 `FactObserver`。
- **带世代盐快照与惰性历史冷启动**：`checkpointRecord` 的 `EventID` 携带单调递增快照世代序号，根除 ABA 内容哈希吞帧导致已结算状态复活；`RestoreScope` 优先扫描 `active.log` 帧头定位检查点并恢复 `rotatedFloor`，仅对 `Seq > minCutSeq` 的尾部未快照业务帧读取正文，休眠已归档会话实现零 `history.log` 正文读取；零待办以显式空态整块替换。
- **单作用域单次核销审批与唯一账本**：`ApprovalManager`（经 `Host.Approvals()` / `Run.Approvals()` 唯一暴露，编程式 `WithApprovals` 亦统一注册进 `checkpoint.Consumer`）将带完整会话地址的审批事实与快照归位 `durable.Session(addr)`；批准单被消费一次即落盘 `ApprovalConsumed` 阻止无限重放，被拒单与逾期未用批准单均受 `ExpiresMs` TTL 约束失效。
- **静默围栏、独立 `cleanupCtx` 与零吞错停机排空**：`Run.Close` / `Host.Close` 在 `CloseRequest` 预算内先停止后台模块周期协程、排空常驻循环、异步 `subagentClosers` 与投递重试（超期未收束者记入 `DrainReport.Unsettled`），随后以独立于外部已取消信号 `ctx` 的有界 `cleanupCtx` 对 `Framework` 与全脏 `Scope` 落盘最终检查点并完成 `rl.Seal` 与存储关闭，任何落盘/封存 I/O 错误无论 `drained` 与否均如实上浮。

### 2.4 原子化全可选 `api/config` 与 `Module` 注册表（`api/config`、`api/plugin`、`assembly/modules.go`）

- **单一真源声明形态**（`api/config/{config,decode,plugin_mount}.go`）：
  - 工具引用支持裸宿主工具名（如 `- read_file`、`- exec`）与委派简写（`- { agent: <id>, description_file: ..., event_params: ... }`）；
  - 提示词与描述支持 `builtin:<name>` 内建嵌入模板（真源 `resources/prompts/`），多文件 `system_prompt.files` 聚合全文件哈希计算 `PromptVersion`；加载期校验声明提示词文件与 `skill_dirs` 目录存在可读，缺失即拒启动；
  - 单一 Agent 声明非零 `memory.engine.embedding` 时由 `assembly` 调用 `memory/embedder.New` 装配真实向量引擎（缺失 `api_key_env` 或跨 Agent 声明冲突即拒启动）；
  - 顶层与 agent 级 `plugins:` 经 `MergePluginMounts` 消减（顶层与 Agent 级 `-name` 禁用均被记录，顶层 `-compress` 不会被正数 `context_window` 强行加回）；
  - `file.base_dir` / `file.read_roots`（自动并入该 Agent 的只读 `skill_dirs`）统一取代已物理删除的 `read_root`；同时物理移除 `max_tool_iterations`、`telemetry.endpoint`、`meditation`/`governance`/`telemetry`/`storage` 专属节与 `reload`/`archive`/`retention_windows`/`config_watch` 旧键，命中即返回未知键错误。
- **模块注册表与作用域隔离**（`api/plugin/module.go`、`assembly/modules.go`）：七个标准模块（`delivery`、`compress`、`approval`、`governance`、`meditation`、`telemetry`、`rl`）统一经 `Registry.BuildAll` 单次构建，`scopedConsumer` 严格按 `AgentID` 过滤会话事实与快照切片；`meditation` 经 `WithPortsResolver` 按精确 `AgentID` 受权消费，免 `send` 工具将非空结论按 `deliver_to` 投递至活跃业务会话（排除反思会话自身）且仅在成功消费后落盘 `discharge` 水位。

## 3. 同构执行核与工具面（`runtime/agent`、`tool/`）

- **主/子 Agent 纯粹单轮同构执行**：`runtime/agent/loop.go` 将全序格治理裁决、`FailClosed` 工具结果事实落盘、多帧流式 `Delta` 增量聚合、全事实单次规范 `FactObserver` 观测与单点 `RoleSystem` 组装内聚在内核 `Loop` 中（主/子路径零双 `RoleSystem` 重复注入，动态 `call_subagent` 命中已声明 Agent 时优先继承目标 Agent 自身配置且经 `sampledModel.EffectiveGenerationConfig` 透传生效采样），且 `tool/subagent -> features/rl` 显式禁止。
- **共享 MCP 借用与统一文件工具**：`borrowedToolSet` 经 `ServerRegistry.Borrow` 持有共享 MCP 引用计数并在关闭时归还，避免子 Agent 提前释放共享连接；`tool/file` 统一承接 `base_dir` 与多根 `read_roots`（`read_file`）。
- **实例绑定技能账本**：`runtime/state.SkillLedger`（`runtime/state/skills.go`）挂载在不可变 `Bindings` 实例上，通过上下文 `WithSkillLedger` 按会话地址记录已加载技能，彻底消除进程级全局可变映射。
- **工具包职责**：
  - `tool/exec`：受控命令执行与 `tmux` 异步会话生命周期。
  - `tool/file`：读写、列举、搜索与替换文件工具，严格受 `base_dir` 与 `read_roots` 约束。
  - `tool/knowledge`：纯技能工具面（`skill_search`、`skill_load`）；`read_file` 等文件读写统一归属 `tool/file` 多根沙箱（`base_dir` / `read_roots`）。
  - `tool/mcp`：MCP 惰性注册、发现与调用桥接。
  - `tool/recall`：基于单层 `FactStore` 与 `memory/search` 的记忆召回工具。
  - `tool/spec`：规格与工作计划管理工具（按 ADR-0008 保留）。
  - `tool/subagent`：基于显式声明委派与 `agent` 端口的子 Agent 调用器。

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
- **组合根边界**：`assembly/` 仅含 7 个生产文件（`host.go`、`host_document.go`、`run.go`、`wiring.go`、`modules.go`、`tools.go`、`diagnostics.go`），其中 `host_document.go` 仅负责规范化路径锚定与原生模型构造，单一配置模型与解码器归位 `api/config`。
- **三个独立 Go Module**：根模块 `.` 与两个宿主示例 `examples/cli-host`、`examples/wechat-bot` 各自维护独立 `go.mod`（通过 `replace` 指向主仓），不将宿主传输依赖引入核心框架；因此构建、静态检查与竞态测试必须显式覆盖全部三个模块。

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
| [0009](adr/0009-feature-endpoint-and-pure-three-hooks.md) | 特性终点收敛与纯三挂点闭合 | accepted（附 atomic-config-and-dataflow-closure 修订节） |
