# tagent

事件驱动、静态装配的 Go Agent 框架。以单一事实存储、三挂点同构管线与参数化模块注册表连接输入、任务、工具、记忆与宿主，支持可恢复的长期运行。

## 核心架构（ADR-0008 / ADR-0009 / ADR-0010）

> 注：ADR-0010 极简开放内核已落地为当前主线架构，取代 ADR-0008 / ADR-0009 中冲突的内置重型状态机与私有后门条款。

- **单一原子化 `api/config` 静态不可变装配与有界真排空**：废止 ADR-0007 运行期多代热更并移除 `api/document`；`api/config` 统一支持 `builtin:<name>` 内建模板、裸工具名与 `{ agent: <id>, ... }` 委派简写、`MergePluginMounts` 消减（含顶层 `-compress` 禁用继承）及正数 `context_window` 自动启用 `compress`；ADR-0010 将顶层 `compress_threshold` / `keep_recent_tasks` 收拢至 `compress` 插件 `with` 参数；配置经 strict 解码并在加载期一次性锚定 `baseDir`（校验 `skill_dirs` 存在、`memory/embedder` 统一继承顶层 `decl.Providers`）；`Run.Close` 先停止后台写者并有界排空子任务，再以独立有界 `cleanupCtx` 统一执行插件 `Bundle.Close`（前置于最终检查点）并零吞错落盘最终检查点、关闭存储。
- **单一七方法 `FactStore`、`GuardFactStore` 与可丢弃派生快照**（`api/durable`、`memory/ledger`、`memory/search`）：`api/durable.FactStore` 收敛为 `AppendCommitted`、`Get`、`Scan`（严格单调 `Seq` 升序）、`ListScopes`、`SaveCheckpoint`、`LoadCheckpoint`、`Close` 七方法单一接口（消除 `memory/ledger.ScopeLister` 私有断言，移除 `RotateToHistory` / `ReadSlice`），统一由 `GuardFactStore` 强验入站 `Validate`/SHA256 与出站 `Scope`/单调 `Seq`/SHA256，并以 `durabletest.VerifyFactStore` 作为准入验真标准；内置文件存储仅维护单文件只追加日志与同目录原子快照（卸除双文件在线轮转与 `rotate.intent`），`LoadCheckpoint` 未命中/损坏/`CutSeq > maxFactSeq` 自动丢弃并退回 `Seq=1` 全链重放（重放遇 `ErrArchiveCorrupt` fail-closed 上抛），`SaveCheckpoint` 写失败保留脏标记而不伪报事实提交失败；派生检索经 `MemoryIndex`（内置 `StoreIndex` 有界异步预热队列且错误转记损隔离）与 `HydrateAuthorizedHits` 二次核验水合闭环，`tool/recall` 对外部非 `EventBody` 事实容错跳过。
- **纯三挂点同构管线、受权 `ModuleEnv` 与零后门组合根**（`api/plugin`、`features/rl`）：`PreHook[T]` / `PostHook[T]` 泛型钩子配合顺序无关的全序格 `Verdict{Allow < Hold < Deny}`，且 `ComposePre` 强制冻结身份主键防篡改；`api/plugin.ModuleEnv` 提供 `{Facts ScopedFactReader, Waker ScopedWaker, Committer ScopedFactCommitter, ContextWindow int}` 受权句柄，`api/plugin.Bundle` 提供 `Order`、`BackgroundSessions` 与统一前置 `Close`；内置 7 个标准模块 100% 经公开契约平权装配，物理清零组合根模块专属后门；`features/rl` 收敛为三挂点薄流式单 JSONL `Sink` 发射器（卸除在线 `swap` 换页、`gen-NNNNNN` 目录状态机、`seal.json` 校验器与 `features/rl/sample`）；`Run.Diagnostics(ctx, filter)` 通用 `Modules` 表自报诊断。
- **`Session(Source)` 单账本异步 `task`、两阶段回流与锁外 `trampoline` 同步排空**（`runtime/checkpoint`、`runtime/task`、`runtime/task/approval`）：核心异步 `task` 收敛为唯一归属发起会话 `Session(Source)` 的单一 `StatefulConsumer`（仅围绕 `TaskAdmitted -> TaskSettled -> TaskConsumed` 三类链上事实，卸除 `DurableCommit` / `Mailbox` 双余账本），非阻塞委派完成后先幂等落盘 `TypeFeedback` 与父回合输出再核销 `TaskConsumed`，冷启动时对在途未结算异步任务诚实结算为 `StatusInterrupted` 并连同已终态未消费任务一并唤醒源会话；`StatefulConsumer` 严格纯内存化，`FactObserver` 在释放 `scopeFence` 后于当前调用协程内按真实 `Seq` 单调顺序以 `trampoline` 方式同步排空；会话级审批账本归位 `durable.Session(addr)` 并由 `Host.Approvals()` 唯一暴露（支持事件驱动 `OnPending` 推送），批准单单次核销（`ApprovalConsumed` 上链防重放）。
- **参数化 `Module` 注册表、同构子 Agent 与宿主机 OS 账号隔离**（`api/config`、`api/plugin`、`assembly/modules.go`、`tool/subagent`、`tool/file`、`tool/exec`）：`delivery`、`compress`、`approval`、`governance`、`meditation`、`telemetry`、`rl` 全部经 `plugins:` 声明平权挂载；主/子 Agent 单 `RoleSystem` 同构并经 `ServerRegistry.Borrow` 引用计数安全借用共享 MCP 连接；未显式配置 `file.base_dir` 严禁挂载文件写工具，不做应用层文件/进程伪沙箱，物理访问控制归位宿主机操作系统账号管理（`agents[*].exec.user` 原生支持按 OS 账号隔离执行，切换失败 fail-closed 拒绝 `ErrExecUserUnavailable`）；`tool/subagent` 物理移除 `agentsfile.go` 及 `agents_file` 动态读盘面，保留静态已声明目标白名单（`ErrTargetUnauthorized`）、静动态委托环检测（`ErrDelegationCycle`）与显式空工具边界。

详见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)、[docs/LINT_AND_CI.md](docs/LINT_AND_CI.md)、[docs/adr/0008-static-assembly-and-uniform-contracts.md](docs/adr/0008-static-assembly-and-uniform-contracts.md)、[docs/adr/0009-feature-endpoint-and-pure-three-hooks.md](docs/adr/0009-feature-endpoint-and-pure-three-hooks.md) 与 [docs/adr/0010-minimal-open-kernel.md](docs/adr/0010-minimal-open-kernel.md)。

## 仓库目录（三 Go Module）

| 路径 | 职责 |
|---|---|
| `api/` | 稳定契约词汇：`config`、`durable`、`event`、`model`、`plugin`、`view` |
| `assembly/` | 极薄静态组合根：`Boot` / `Assemble`、`Run`、模块注册表、开放端口注入与只读诊断 |
| `runtime/` | 执行内核：`agent`、`checkpoint`、`compress`、`delivery`、`query`、`state`、`task`（含 `approval`） |
| `memory/` | 单文件帧日志与快照 `ledger`、段龄重折 `replay`、派生检索 `search`（`MemoryIndex` / `HydrateAuthorizedHits`）、`embedder` |
| `features/` | 可选平权特性模块：`evolution/{governance,meditation}`、`telemetry`、`rl`（薄流式单 JSONL 发射器） |
| `tool/` | 工具实现：`exec`、`file`、`knowledge`、`mcp`、`recall`、`spec`、`subagent`（静态白名单委派） |
| `cli/` | 宿主命令壳（`invoke` / `query` / `start`）与鉴权诊断面 |
| `internal/bench/` | 零凭据公开微基准（见 [internal/bench/README.md](internal/bench/README.md)） |
| `examples/cli-host/` | 独立 Go module：零凭据最小命令行宿主（见 [examples/cli-host/README.md](examples/cli-host/README.md)） |
| `examples/wechat-bot/` | 独立 Go module：完整渠道与工具面宿主（见 [examples/wechat-bot/README.md](examples/wechat-bot/README.md)） |
| `resources/prompts/` | 运行期系统与工具提示词资产及 `builtin:<name>` 嵌入模板真源 |
| `golden/runtime/` | 架构依赖 DAG、ADR-0006 守护注册表、段龄与验收金样 |
| `scripts/` | 统一 Lint、3-module Race 门禁、`codetools`、`comment_policy` 与运维辅助脚本 |
| `tests/integration/` | 12 个端到端契约集成测试包 |
| `docs/` | [ARCHITECTURE.md](docs/ARCHITECTURE.md)、[LINT_AND_CI.md](docs/LINT_AND_CI.md) 与架构裁决 `docs/adr/0001..0010.md` |

## 架构裁决记录（ADR）

- [0001](docs/adr/0001-dev-reverse-sync.md) dev 分支反向同步纪律
- [0002](docs/adr/0002-delivery-obligations-as-chain-facts.md) 交付义务作为链上事实
- [0003](docs/adr/0003-meditation-trigger-is-a-state-machine.md) 冥想触发是状态机
- [0004](docs/adr/0004-feature-mounting-is-a-plugin-registry.md) 特性挂载是插件注册表
- [0005](docs/adr/0005-reflection-subject-is-the-host-itself.md) 反思对象是宿主自身
- [0006](docs/adr/0006-three-hooks-is-the-core-iteration-principle.md) 三挂点是核心迭代原则
- [0007](docs/adr/0007-generation-scoped-runtime-plugin-lifecycle.md) 运行期代际插件生命周期（已被 ADR-0008 废止）
- [0008](docs/adr/0008-static-assembly-and-uniform-contracts.md) 静态装配与统一度量衡契约
- [0009](docs/adr/0009-feature-endpoint-and-pure-three-hooks.md) 特性终点收敛与纯三挂点闭合（冲突的内置重型状态机条款已由 ADR-0010 取代）
- [0010](docs/adr/0010-minimal-open-kernel.md) 极简开放内核与有所接受的能力护栏（当前代码态）

## 构建、验证与 CI

需要 Go `>= 1.24.1`（与 `go.mod` 一致）与 Python 3（纯标准库，无第三方 pip 依赖）；含 `tool/exec` 与 `wechat-bot` 烟雾测试需安装 `tmux`。

```bash
# 全量静态门禁（三模块 gofmt / verify / build / vet、注释策略、ADR-0006/0008 守卫、架构 DAG 与 CI 契约）
bash scripts/lint.sh

# 三模块完整数据竞争验证（根模块 + examples/cli-host + examples/wechat-bot）
bash scripts/gates/race_check.sh

# 本地提交前全链路预检（等价于 .github/workflows/ci.yml）
bash scripts/preflight.sh

# 可选：启用本地 pre-commit 钩子
git config core.hooksPath scripts/hooks
```

## 许可

见 [LICENSE](LICENSE)。
