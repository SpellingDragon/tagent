# tagent 架构总览

本文档描述 tagent 在 [ADR-0008](adr/0008-static-assembly-and-uniform-contracts.md) 之后的现行架构：以**启动期静态不可变装配**取代运行期多代热更，并在 [ADR-0006](adr/0006-three-hooks-is-the-core-iteration-principle.md) 三挂点之上确立四大统一度量衡契约。

## 1. 设计总纲

1. **静态装配，进程排空重启换配置**：宿主文档经 `api/config` strict 解码一次，启动期构建不可变只读绑定表 `runtime/state.Bindings`；不存在 `(*Host).Reload`、代际状态机或候选期全局污染。配置修改通过进程级优雅排空重启生效。
2. **三挂点唯一轨道（ADR-0006）**：所有功能演进收敛于事件生产 $x$、插件管线 $f(x)$ 与事实消费 $g(x)$。未登记旁路账本、特性专属配置节、装配根专属解析符号均由 `scripts/gates/` 机械拦截。
3. **内外平权**：核心消费者（`delivery`、`compress`、`approval`）与可选特性（`governance`、`meditation`、`telemetry`、`rl`）全部实现同一公开 `api/plugin.Module` 契约，经 `plugins:` 声明与统一注册表参数化装配。

## 2. 四大统一度量衡契约

### 2.1 6 角色单层 `FactStore`（`api/durable`、`memory/ledger`）

`api/durable.FactStore`（`api/durable/fact_store.go`）是全仓唯一的持久化真相接口，由 `memory/ledger` 单层帧日志（`memory/ledger/factstore.go`）与内存实现（`memory/ledger/memory_factstore.go`）承接：

- **作用域隔离**：每个 `durable.Scope`（`Session(addr)` 或 `Framework()`）独占目录 `sessions/<agent>/<session>/active.log`（及只追加的 `history.log`），不再存在多层段仓、双写镜像或 `kvOriginalStore` 多键套娃。
- **6 项生产角色**：事实写入与追加、按作用域与前缀范围扫描、按身份精确读取、按顺序号/边界轮转归档、显式 `Sync` 与全局根写锁、以及面向检视/检索的只读读取面。
- **诚实持久与损坏拒绝**：写入路径全目录树 `fsync`；每条记录带 CRC32C 校验；日志中部出现零帧或损坏帧时拒绝静默截断，返回具名错误 `ErrArchiveCorrupt`。
- **检索与重折**（`memory/replay`、`memory/search`）：`memory/replay` 按段龄规则执行有界重折（金样钉在 `golden/runtime/fold_plan_golden.json`）；`memory/search.StoreSearcher` 对单层帧日志单遍解码，并维护扫描抗抖动的有界向量缓存。

### 2.2 同构三挂点管线与单一 `Verdict`（`api/plugin`）

`api/plugin/hooks.go`、`verdict.go`、`material.go` 将所有前置拦截与后置观察统一到两套泛型函数签名与一个不可变裁决值：

```go
type PreHook[T any] func(ctx context.Context, in T) (T, Verdict, error)
type PostHook[T any] func(ctx context.Context, fact T) error
```

- **单一 `Verdict`**：`Allow()`、`Hold(reason, rule, ref)`、`Deny(reason, rule)`；`ComposePre` 按注册顺序串联执行，遇到首个 `IsBlocking()` 裁决即短路。
- **三类核心载荷**：`RequestHook = PreHook[RequestPayload]`（模型请求前）、`CallHook = PreHook[CallPayload]`（工具调用前治理/审批）、`DeliveryHook = PreHook[DeliveryPayload]`（出站交付前）与 `FactObserver = PostHook[FactObservation]`（事实提交后观察）。
- **统一管线对象**：`api/plugin.Flow`（别名 `Pipeline`）由 `NewFlow(bundles...)` 一次性装配并负责按序 `Close`。

### 2.3 二维显式空态恢复协议（`api/plugin`、`runtime/checkpoint`）

`api/plugin.StatefulConsumer` 定义统一有状态消费者接口（`Name`、`Apply`、`Snapshot`、`Restore`），由 `runtime/checkpoint.Consumer`（`runtime/checkpoint/quiet.go`）统一编排：

- **二维水位**：按 `(consumerName, scope)` 独立维护 `WaterMark`，不存在全局一维 `restoredSlices` 误判或内置 `fallbackSlices` 豁免名单。
- **显式空态**：当某个消费者在作用域内无待办状态时，快照显式记录空态载荷；恢复时整块替换内存态，杜绝重启后“空切片复活旧账”或绕过检查点全量扫描。
- **静默围栏**：`runtime/checkpoint.Fence` 协调会话级与全局级静默排空，保障检查点落盘与进程关闭时在途事务边界一致。

### 2.4 参数化 `PluginMount` 与 `Module` 注册表（`api/config`、`api/plugin`、`assembly/modules.go`）

- **声明形态**（`api/config/plugin_mount.go`）：在宿主 YAML 的 `plugins:` 列表中以裸名（`- approval`）或参数对象（`- name: compress` + `with: { context_window: 32000 }`）声明，经 `DecodeStrict` 严格校验，任何未知配置键或已移除旧键（如 `reload`、`archive`、`retention_windows`、`config_watch`）在创建任何工作目录前即返回 `config.ErrUnknownConfigKey`。
- **模块注册表**（`api/plugin/module.go`）：所有内置与外部特性实现 `Module`（`Name()`、`Build(ctx, env, params) (Bundle, error)`）并登记在 `assembly/modules.go` 的单一注册表中；`Registry.BuildAll` 按声明参数构造所有模块并合成为只读 `*plugin.Flow`，任一模块参数非法或构建失败时自动回滚关闭已构建模块。

## 3. 同构执行核与工具面（`runtime/agent`、`tool/`）

- **主/子 Agent 同构执行**：`runtime/agent/loop.go` 将 `PreHook[CallPayload]` 治理裁决与 `FailClosed` 工具结果事实落盘内聚在内核 `Loop.dispatch` 中；主 Agent 与经 `tool/subagent` 委派的子 Agent 经过完全一致的治理、审批、落盘与诊断路径，无双份循环实现，也无 `tool/* -> features/*` 反向依赖。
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
| [0008](adr/0008-static-assembly-and-uniform-contracts.md) | 静态装配与统一度量衡契约 | accepted（现行总纲） |
