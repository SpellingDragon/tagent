# tagent

事件驱动、静态装配的 Go Agent 框架。以单一事实存储、三挂点同构管线与参数化模块注册表连接输入、任务、工具、记忆与宿主，支持可恢复的长期运行。

## 核心架构（ADR-0008 / ADR-0009）

- **启动期静态不可变装配与有界真排空**：废止 ADR-0007 运行期多代热更；配置经 strict 解码一次构建不可变 `runtime/state.Bindings`，物理清零 `meditation`/`governance`/`telemetry`/`storage` 旧专属节并由 `Run.Close` 在截止时间内有界排空、落盘全受触碰作用域检查点。
- **6 角色单层 `FactStore`**（`api/durable`、`memory/ledger`）：每个 `Scope` 一条 CRC32C 校验帧日志（`active.log` + `history.log`），全目录树 `fsync`，`history.log` 零静默截断、`ReadSlice` 整帧校验，损坏必返 `ErrArchiveCorrupt`；`memory/search` 采用支持冷 `protected` 降级的双段 SLRU 向量缓存。
- **纯三挂点同构管线**（`api/plugin`）：`PreHook[T]` / `PostHook[T]` 泛型钩子配合单一 `Verdict{Allow, Hold, Deny}` 短路裁决，贯穿请求、工具调用与交付；`governance` `hold` 经 `CallPayload.Meta` 协议委托 `approval` 统一建单（无审批器时 fail-closed），`meditation` 与 `rl` 完全自包含运作并经通用 `Modules` 表自报诊断。
- **原子围栏检查点与单作用域恢复**（`runtime/checkpoint`、`runtime/task/approval`）：按 `(consumer, scope)` 独立追踪单一水位，提交与快照由原子写围栏互斥，冷启动先读帧头后按需重放尾部正文；会话级审批事实与快照统一落入 `durable.Session(addr)`。
- **参数化 `Module` 注册表与单轮同构子 Agent**（`api/config`、`api/plugin`、`assembly/modules.go`、`tool/subagent`）：`delivery`、`compress`、`approval`、`governance`、`meditation`、`telemetry`、`rl` 全部经 `plugins:` 声明平权挂载；主/子 Agent 共享同一 `runtime/agent.Loop` 治理、完整声明工具面（含 `exec`/`mcp_*`）与单次规范 `FactObserver` 观测，`golden/runtime/` 四大守卫表全表零例外。

详见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)、[docs/LINT_AND_CI.md](docs/LINT_AND_CI.md)、[docs/adr/0008-static-assembly-and-uniform-contracts.md](docs/adr/0008-static-assembly-and-uniform-contracts.md) 与 [docs/adr/0009-feature-endpoint-and-pure-three-hooks.md](docs/adr/0009-feature-endpoint-and-pure-three-hooks.md)。

## 仓库目录（三 Go Module）

| 路径 | 职责 |
|---|---|
| `api/` | 稳定契约词汇：`config`、`document`、`durable`、`event`、`model`、`plugin`、`view` |
| `assembly/` | 极薄静态组合根：`Boot` / `Assemble`、`Run`、模块注册表与只读诊断 |
| `runtime/` | 执行内核：`agent`、`checkpoint`、`compress`、`delivery`、`query`、`state`、`task`（含 `approval`） |
| `memory/` | 单层帧日志 `ledger`、段龄重折 `replay`、单遍检索与扫描抗抖动缓存 `search`、`embedder` |
| `features/` | 可选平权特性模块：`evolution/{governance,meditation}`、`telemetry`、`rl`（含 `sample`） |
| `tool/` | 工具实现：`exec`、`file`、`knowledge`、`mcp`、`recall`、`spec`、`subagent` |
| `cli/` | 宿主命令壳（`invoke` / `query` / `start`）与鉴权诊断面 |
| `bench/`、`internal/bench/` | 评测框架与零凭据公开微基准（见 [internal/bench/README.md](internal/bench/README.md)） |
| `examples/cli-host/` | 独立 Go module：零凭据最小命令行宿主（见 [examples/cli-host/README.md](examples/cli-host/README.md)） |
| `examples/wechat-bot/` | 独立 Go module：完整渠道与工具面宿主（见 [examples/wechat-bot/README.md](examples/wechat-bot/README.md)） |
| `resources/prompts/` | 运行期系统与工具提示词资产 |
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
