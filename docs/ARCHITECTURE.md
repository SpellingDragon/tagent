# tagent 架构总览

本文档描述 tagent 在 [ADR-0008](adr/0008-static-assembly-and-uniform-contracts.md) 与 [ADR-0009](adr/0009-feature-endpoint-and-pure-three-hooks.md) 之后的现行架构：以**启动期静态不可变装配**取代运行期多代热更，在 [ADR-0006](adr/0006-three-hooks-is-the-core-iteration-principle.md) 三挂点之上确立四大统一度量衡契约，并完成五域特性终点收敛与零例外封口。

## 1. 设计总纲

1. **静态装配，进程排空重启换配置**：宿主文档经 `api/config` strict 解码一次，启动期构建不可变只读绑定表 `runtime/state.Bindings`；不存在 `(*Host).Reload`、代际状态机或候选期全局污染。配置修改通过进程级优雅排空重启生效。
2. **三挂点唯一轨道（ADR-0006）**：所有功能演进收敛于事件生产 $x$、插件管线 $f(x)$ 与事实消费 $g(x)$。未登记旁路账本、特性专属配置节、装配根专属解析符号均由 `scripts/gates/` 机械拦截。
3. **内外平权**：核心消费者（`delivery`、`compress`、`approval`）与可选特性（`governance`、`meditation`、`telemetry`、`rl`）全部实现同一公开 `api/plugin.Module` 契约，经 `plugins:` 声明与统一注册表参数化装配。

## 2. 四大统一度量衡契约

### 2.1 6 角色单层 `FactStore`（`api/durable`、`memory/ledger`）

`api/durable.FactStore`（`api/durable/fact_store.go`）是全仓唯一的持久化真相接口，由 `memory/ledger` 单层帧日志（`memory/ledger/factstore.go`）与内存实现（`memory/ledger/memory_factstore.go`）承接：

- **作用域隔离**：每个 `durable.Scope`（`Session(addr)` 或 `Framework()`）独占目录 `sessions/<agent>/<session>/active.log`（及只追加的 `history.log`），不再存在多层段仓、双写镜像或 `kvOriginalStore` 多键套娃。
- **6 项生产角色**：事实写入与追加、按作用域与前缀范围扫描、按身份精确读取、按顺序号/边界轮转归档、显式 `Sync` 与全局根写锁、以及面向检视/检索的只读读取面。
- **诚实持久与损坏拒绝**：写入路径全目录树 `fsync`；每条记录带 CRC32C 与 `PayloadSHA256` 校验；`history.log` 禁止任何静默尾截断，`active.log` 严格限定半帧边界，`ReadSlice` 强制整帧校验，损坏必返回具名错误 `ErrArchiveCorrupt`；冷休眠 `Scope` 索引有界驻留。
- **检索与重折**（`memory/replay`、`memory/search`）：`memory/replay` 按段龄规则执行有界重折（金样钉在 `golden/runtime/fold_plan_golden.json`）；`memory/search.StoreSearcher` 对单层帧日志单遍解码，维护支持冷 `protected` 降级淘汰的双段 SLRU 向量缓存并随翻页扩展双腿 TopK。

### 2.2 同构三挂点管线与单一 `Verdict`（`api/plugin`）

`api/plugin/hooks.go`、`verdict.go`、`material.go` 将所有前置拦截与后置观察统一到两套泛型函数签名与一个不可变裁决值：

```go
type PreHook[T any] func(ctx context.Context, in T) (T, Verdict, error)
type PostHook[T any] func(ctx context.Context, fact T) error
```

- **单一 `Verdict`**：`Allow()`、`Hold(reason, rule, ref)`、`Deny(reason, rule)`；`ComposePre` 按注册顺序串联执行，遇到首个 `IsBlocking()` 裁决即短路；前序 `governance` 命中 `hold` 时通过 `CallPayload.Meta` 协议交由后序 `approval` 统一建单（无审批器时 fail-closed 转为 `Deny`），无 `features/evolution/governance -> runtime/task/approval` 依赖边。
- **三类核心载荷**：`RequestHook = PreHook[RequestPayload]`（模型请求前）、`CallHook = PreHook[CallPayload]`（工具调用前治理/审批）、`DeliveryHook = PreHook[DeliveryPayload]`（出站交付前）与 `FactObserver = PostHook[FactObservation]`（事实提交后单次规范观测）。
- **统一管线与可选诊断**：`api/plugin.Flow`（别名 `Pipeline`）由 `NewFlow(bundles...)` 一次性装配并负责按序 `Close`；可选模块经 `Bundle.Diagnostics` 自报只读读数并汇总至 `assembly.DiagnosticReport.Modules` 通用映射，组合根零特性硬编码与零具象强转。

### 2.3 二维显式空态恢复与原子围栏协议（`api/plugin`、`runtime/checkpoint`、`runtime/task/approval`）

`api/plugin.StatefulConsumer` 定义统一有状态消费者接口（`Name`、`Apply`、`Snapshot`、`Restore`），由 `runtime/checkpoint.Consumer`（`runtime/checkpoint/quiet.go`）统一编排：

- **二维水位与原子写围栏**：按 `(consumerName, scope)` 独立维护 `WaterMark`，不存在全局一维 `restoredSlices` 误判或内置 `fallbackSlices` 豁免名单；同一 `Scope` 内 `FactStore.Append + ApplyFact` 与 `CheckpointScope` 的 `Scan(cut) + Snapshot` 由原子写围栏严格互斥，消除切口撕裂。
- **帧头优先冷启动与显式空态**：`RestoreScope` 第一阶段仅以 `HeadersOnly` 定位检查点，仅对 `Seq > minCutSeq` 的尾部未快照业务帧读取正文，休眠已快照会话实现零正文读取；零待办以显式空态整块替换；会话级审批事实与快照统一归位 `durable.Session(addr)`，杜绝已拒审批重启复活。
- **静默围栏与有界排空**：`runtime/checkpoint.Fence` 配合 `Run.Close` / `Host.Close` 在截止时间预算内真排空常驻循环、投递重试与受控子任务，落盘 `Framework` 与全部受触碰会话检查点。

### 2.4 参数化 `PluginMount` 与 `Module` 注册表（`api/config`、`api/plugin`、`assembly/modules.go`）

- **零兼容声明形态**（`api/config/plugin_mount.go`）：在宿主 YAML 的 `plugins:` 列表中以裸名（`- approval`）或参数对象（`- name: compress` + `with: { context_window: 32000 }`）声明，经 `DecodeStrict` 严格校验，任何未知配置键或已退场专属节（`meditation`、`governance`、`telemetry`、`storage`、`reload`、`archive`、`retention_windows`、`config_watch`）在创建任何工作目录前即返回 `config.ErrUnknownConfigKey`，`golden/runtime/schema_allowlist.json` 全表零例外。
- **模块注册表**（`api/plugin/module.go`）：所有内置与外部特性实现 `Module`（`Name()`、`Build(ctx, env, params) (Bundle, error)`）并登记在 `assembly/modules.go` 的单一注册表中；`Registry.BuildAll` 按声明参数构造所有模块并合成为只读 `*plugin.Flow`，`meditation` 与 `rl` 均完全经三挂点与标准 `ModuleEnv` 自包含运作，任一模块参数非法或构建失败时自动回滚关闭已构建模块。

## 3. 同构执行核与工具面（`runtime/agent`、`tool/`）

- **主/子 Agent 纯粹单轮同构执行**：`runtime/agent/loop.go` 将 `PreHook[CallPayload]` 治理裁决、`FailClosed` 工具结果事实落盘、全事实单次规范 `FactObserver` 观测与尾部动态 `RoleSystem` 组装内聚在内核 `Loop` 中；动态与声明式子 Agent 共享完整工具面（含 `exec`/`mcp_call`/`mcp_discover`）与实例级 `Flow` 治理，无 `Loop.SetCapture` 专口、无未接线的多轮 `continuationTable` 孤岛，且 `tool/subagent -> features/rl` 显式禁止。
- **实例绑定技能账本**：`runtime/state.SkillLedger`（`runtime/state/skills.go`）挂载在不可变 `Bindings` 实例上，通过上下文 `WithSkillLedger` 按会话地址记录已加载技能，彻底消除进程级全局可变映射。
- **工具包职责**：
  - `tool/exec`：受控命令执行与 `tmux` 异步会话生命周期。
  - `tool/file`：读写、列举、搜索与替换文件工具，严格受写根约束。
  - `tool/knowledge`：知识检索与外部文档辅助工具。
  - `tool/mcp`：MCP 发现与调用桥接。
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
                                           └──► api/{config,document,durable,event,model,plugin,view}
```

- **单向无环 DAG**：全部一方产品包及其允许依赖边显式登记在 `golden/runtime/architecture.json`，由 `scripts/gates/check_runtime_architecture.py` 在每次 Lint 与 CI 中机械核验，禁止通配符豁免。
- **组合根边界**：`assembly/` 仅含 7 个生产文件（`host.go`、`host_document.go`、`run.go`、`wiring.go`、`modules.go`、`tools.go`、`diagnostics.go`），只负责静态配置解码、打开单层 `FactStore`、解析统一 `Module` 注册表与暴露 `Boot`/`Assemble`/`Invoke`/`Query`/`Diagnostics`/`Close` 公共入口。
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
| [0009](adr/0009-feature-endpoint-and-pure-three-hooks.md) | 特性终点收敛与纯三挂点闭合 | accepted（现行终态） |
