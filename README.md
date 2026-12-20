# tagent

事件驱动、静态装配的 Go Agent 框架。以单一事实存储、三挂点同构管线与参数化模块注册表连接输入、任务、工具、记忆与宿主，支持可恢复的长期运行。

## 核心架构（ADR-0008 / ADR-0009）

- **单一原子化 `api/config` 静态不可变装配与有界真排空**：废止 ADR-0007 运行期多代热更并移除 `api/document`；`api/config` 统一支持 `builtin:<name>` 内建模板、裸工具名与 `{ agent: <id>, ... }` 委派简写、`MergePluginMounts` 消减（含顶层 `-compress` 禁用继承）及正数 `context_window` 自动启用 `compress`；配置经 strict 解码并在加载期一次性锚定 `baseDir`（校验 `skill_dirs` 存在并自动纳入只读 `ReadRoots`、按 `memory.engine.embedding` 装配真实 `memory/embedder` 缺密钥拒启动），物理清零 `read_root`、`max_tool_iterations`、`telemetry.endpoint` 及旧专属节；`Run.Close` 先停止后台写者并有界排空子任务，再以独立有界 `cleanupCtx` 零吞错对 `Framework` 与全脏 `Scope` 落盘最终检查点及模块封口。
- **6 角色单层 `FactStore`**（`api/durable`、`memory/ledger`）：每个 `Scope` 一条 CRC32C 校验帧日志（`active.log` + `history.log`），全目录树 `fsync`，`HeadersOnly` 与 `ReadSlice` 整帧校验、`AppendCommitted` 消除双倍 I/O、`RotateToHistory` 借轻量 `rotate.intent` 实现半帧断电 $O(1)$ 截断自愈（无 intent 损坏严返 `ErrArchiveCorrupt`）、冷启动按需惰性加载 `history.log`；`memory/search` 采用 4-bit Count-Min Sketch 频率素描准入并支持冷 `protected` 降级的双段 SLRU 向量缓存。
- **纯三挂点同构管线与全序格裁决**（`api/plugin`）：`PreHook[T]` / `PostHook[T]` 泛型钩子配合顺序无关的全序格 `Verdict{Allow < Hold < Deny}`，贯穿请求、工具调用与交付；`governance` 以 `PreCall` 只读查额配合 `Apply` 事件折叠对称扣减窗口预算；`ModelObserver` 供 `rl`（排他锁下 `gen-NNNNNN/` 运行世代子目录隔离与生效采样透传）与 `telemetry` 单通道观测；`meditation` 经 `WithPortsResolver` 按精确 `AgentID` 受权消费，免 `send` 工具将非空反思结论受权投递至 `deliver_to` 活跃业务会话并在成功消费后推进 `discharge` 水位；`Run.Diagnostics(ctx, filter)` 通用 `Modules` 表自报诊断。
- **受围栏单一提交口、全局单向锁序与单次核销审批**（`runtime/checkpoint`、`runtime/task/approval`）：确立 `checkpoint.scopeFence -> 业务 mu` 全局单向锁序（短锁预占位/锁外 `CommitFact`/失败回滚），同一 `Scope` 写围栏原子执行落盘与折叠并在锁外单次触发 `FactObserver`，运行期达门槛自动拍快照轮转；`checkpointRecord` 携带单调世代序号盐根除 ABA 吞帧；会话级审批账本归位 `durable.Session(addr)` 并由 `Host.Approvals()` 唯一暴露（移除 `BindStore`），批准单执行单次核销（`ApprovalConsumed` 上链防重放）且拒绝单受 TTL 过期约束。
- **参数化 `Module` 注册表、单轮同构子 Agent 与共享 MCP 借用**（`api/config`、`api/plugin`、`assembly/modules.go`、`tool/subagent`）：`delivery`、`compress`、`approval`、`governance`、`meditation`、`telemetry`、`rl` 全部经 `plugins:` 声明平权挂载，`scopedConsumer` 严格按 `AgentID` 隔离状态；主/子 Agent 单 `RoleSystem` 同构（动态按名调用已声明 Agent 优先继承目标自身配置）、共享同一 `runtime/agent.Loop` 治理与完整声明工具面、并经 `ServerRegistry.Borrow` 引用计数安全借用共享 MCP 连接。

详见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)、[docs/LINT_AND_CI.md](docs/LINT_AND_CI.md)、[docs/adr/0008-static-assembly-and-uniform-contracts.md](docs/adr/0008-static-assembly-and-uniform-contracts.md) 与 [docs/adr/0009-feature-endpoint-and-pure-three-hooks.md](docs/adr/0009-feature-endpoint-and-pure-three-hooks.md)。

## 仓库目录（三 Go Module）

| 路径 | 职责 |
|---|---|
| `api/` | 稳定契约词汇：`config`、`durable`、`event`、`model`、`plugin`、`view` |
| `assembly/` | 极薄静态组合根：`Boot` / `Assemble`、`Run`、模块注册表与只读诊断 |
| `runtime/` | 执行内核：`agent`、`checkpoint`、`compress`、`delivery`、`query`、`state`、`task`（含 `approval`） |
| `memory/` | 单层帧日志 `ledger`、段龄重折 `replay`、单遍检索与扫描抗抖动缓存 `search`、`embedder` |
| `features/` | 可选平权特性模块：`evolution/{governance,meditation}`、`telemetry`、`rl`（含 `sample`） |
| `tool/` | 工具实现：`exec`、`file`、`knowledge`、`mcp`、`recall`、`spec`、`subagent` |
| `cli/` | 宿主命令壳（`invoke` / `query` / `start`）与鉴权诊断面 |
| `bench/`、`internal/bench/` | 评测框架与零凭据公开微基准（见 [internal/bench/README.md](internal/bench/README.md)） |
| `examples/cli-host/` | 独立 Go module：零凭据最小命令行宿主（见 [examples/cli-host/README.md](examples/cli-host/README.md)） |
| `examples/wechat-bot/` | 独立 Go module：完整渠道与工具面宿主（见 [examples/wechat-bot/README.md](examples/wechat-bot/README.md)） |
| `resources/prompts/` | 运行期系统与工具提示词资产及 `builtin:<name>` 嵌入模板真源 |
| `golden/runtime/` | 架构依赖 DAG、ADR-0006 守护注册表、段龄与验收金样 |
| `scripts/` | 统一 Lint、3-module Race 门禁、`codetools`、`comment_policy` 与运维辅助脚本 |
| `tests/integration/` | 13 个端到端契约集成测试包 |
| `docs/` | [ARCHITECTURE.md](docs/ARCHITECTURE.md)、[LINT_AND_CI.md](docs/LINT_AND_CI.md) 与架构裁决 `docs/adr/0001..0009.md` |

## 架构裁决记录（ADR）

- [0001](docs/adr/0001-dev-reverse-sync.md) dev 分支反向同步纪律
- [0002](docs/adr/0002-delivery-obligations-as-chain-facts.md) 交付义务作为链上事实
- [0003](docs/adr/0003-meditation-trigger-is-a-state-machine.md) 冥想触发是状态机
- [0004](docs/adr/0004-feature-mounting-is-a-plugin-registry.md) 特性挂载是插件注册表
- [0005](docs/adr/0005-reflection-subject-is-the-host-itself.md) 反思对象是宿主自身
- [0006](docs/adr/0006-three-hooks-is-the-core-iteration-principle.md) 三挂点是核心迭代原则
- [0007](docs/adr/0007-generation-scoped-runtime-plugin-lifecycle.md) 运行期代际插件生命周期（已被 ADR-0008 废止）
- [0008](docs/adr/0008-static-assembly-and-uniform-contracts.md) 静态装配与统一度量衡契约
- [0009](docs/adr/0009-feature-endpoint-and-pure-three-hooks.md) 特性终点收敛与纯三挂点闭合（现行终态）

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
