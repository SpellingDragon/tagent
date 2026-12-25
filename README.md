# tagent

事件驱动、静态装配的极简开放 Go Agent 框架。以单一事实存储、三挂点同构管线与受权平权模块注册表连接输入、异步任务、工具、记忆与宿主，面向长期可恢复运行与宿主机 OS 级物理隔离。

## 设计特性

- **静态不可变装配与两阶段优雅排空**：通过 `assembly.Boot`（YAML strict 解码、相对路径一次性锚定、`builtin:<name>` 内建提示词模板）或 `assembly.Assemble`（代码嵌入式装配）在启动期构建不可变绑定表；配置变更通过进程优雅排空重启生效。`Run.Close` 分两阶段先拒收外部新请求、有界排空在途子任务与回流，再统一关闭模块流、零吞错落盘最终检查点并释放句柄。
- **单一七方法 `FactStore` 与二次水合检索**：`api/durable.FactStore` 以七个方法统一承载单调 `Seq` 事实追加、点查、扫描、作用域枚举与派生检查点读写，外层经 `GuardFactStore` 强验入出站摘要与作用域隔离，并以公开黑盒套件 `durabletest.VerifyFactStore` 作为存储适配器准入标准。派生检索 `MemoryIndex` 仅返回 `(Scope, EventID, Score)` 引用，统一经 `HydrateAuthorizedHits` 验权并回源水合权威正文。
- **三挂点同构管线与受权平权模块**：`PreHook[T]` / `PostHook[T]` 配合顺序无关的全序格 `Verdict{Allow < Hold < Deny}`，由 `ComposePre` 执行深拷贝、身份主键冻结与 `VerdictHold` 参数锁定。7 个内置模块（`delivery`、`compress`、`approval`、`governance`、`meditation`、`telemetry`、`rl`）与第三方模块共享同一公开 `ModuleEnv{Facts, Waker, Committer, ContextWindow}`，按挂载静态隔离读写作用域与内核保留事实类型。
- **单账本异步任务与锁外保序观察**：异步委派收敛于发起会话 `Session(Source)` 的单一 `StatefulConsumer`（`TaskAdmitted -> TaskSettled -> TaskConsumed`），采用先落盘反馈与父回合输出、再核销消费的两阶段幂等回流；冷启动自动将未决任务结算为 `StatusInterrupted` 并唤醒源会话。`FactObserver` 在释放作用域写锁后于当前协程内按 `Seq` 单调顺序以 `trampoline` 同步排空。
- **主子同构执行与宿主机 OS 账号物理隔离**：主/子 Agent 共用同一单轮决策核，通过静态目标白名单、静动态委托环检测、显式空工具清零（`tools: []`）与发起方受权 `handoff.refs` 实施能力收敛。文件工具以 `file.base_dir` 为相对路径基准（未声明禁挂写工具，不设应用层路径伪沙箱），外部命令执行通过 `agents[*].exec.user` 静态绑定宿主机操作系统账号并清洗提权环境。

详细架构与门禁说明见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)、[docs/LINT_AND_CI.md](docs/LINT_AND_CI.md) 与 [docs/adr/0010-minimal-open-kernel.md](docs/adr/0010-minimal-open-kernel.md)。

## 快速开始

需要 Go `>= 1.24.1`；运行 `tool/exec` 异步终端工具或 `wechat-bot` 烟雾测试需安装 `tmux`。

### 1. 运行零凭据命令行宿主示例

```bash
cd examples/cli-host
go run . -c "hello"
# 输出: mock reply: hello

# 开启本地帧日志持久化
go run . -data /tmp/tagent-cli-data -c "remember this"
```

### 2. 代码嵌入式装配（`assembly.Assemble`）

```go
decl := &config.Declaration{
    Entry:  "assistant",
    Agents: []config.AgentSpec{{ID: "assistant", Model: "my-model"}},
}
store, err := ledger.OpenFactStore(ctx, ledger.StorageConfig{
    Type:        ledger.StorageJournal,
    Root:        "/var/lib/tagent/facts",
    WriteRights: true,
})
if err != nil {
    return err
}
defer store.Close()

run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
    "assistant": {Model: nativeModel},
}, assembly.WithFactStore(store))
if err != nil {
    return err
}
defer run.Close(ctx, agent.CloseRequest{Timeout: time.Now().Add(10 * time.Second)})

turn, err := run.Invoke(ctx, assembly.InvokeRequest{
    Address: event.Address{AgentID: "assistant", SessionID: "s-01"},
    Input:   []model.Message{{Role: model.RoleUser, Content: "ping"}},
})
```

声明式 YAML 宿主可直接调用 `host, err := assembly.Boot("tagent.yaml", assembly.WithSender(sender))`，完整生产配置范例见 [examples/wechat-bot/tagent.yaml](examples/wechat-bot/tagent.yaml)。

## 仓库目录结构（三 Go Module）

根模块与两个宿主示例各自维护独立 `go.mod`，核心框架不引入具体聊天通道或传输层依赖：

| 路径 | 职责 |
|---|---|
| `api/` | 稳定公开契约：`config`、`durable`（含 `durabletest`）、`event`、`model`、`plugin`、`view` |
| `assembly/` | 极薄静态组合根：`Boot` / `Assemble`、`Host` / `Run`、标准模块注册表、开放端口注入与诊断聚合 |
| `runtime/` | 执行内核：`agent`、`checkpoint`、`compress`、`delivery`、`query`、`state`、`task`（含 `approval`） |
| `memory/` | 单文件帧日志与快照 `ledger`、段龄折叠 `replay`、派生检索 `search`、向量编码 `embedder` |
| `features/` | 平权扩展模块：`evolution/{governance,meditation}`、`telemetry`（全局 OTel 对接）、`rl`（单流 JSONL 发射器） |
| `tool/` | 工具面实现：`exec`、`file`、`knowledge`、`mcp`、`recall`、`spec`、`subagent` |
| `cli/` | 可选命令与受鉴权 HTTP 诊断壳（`invoke` / `query` / `start`） |
| `resources/prompts/` | 系统与工具提示词真源（编译期嵌入，支持 `builtin:<name>` 引用） |
| `examples/cli-host/` | 独立 Go module：零凭据最小命令行宿主（见 [examples/cli-host/README.md](examples/cli-host/README.md)） |
| `examples/wechat-bot/` | 独立 Go module：多 Agent 常驻微信宿主与部署套件（见 [examples/wechat-bot/README.md](examples/wechat-bot/README.md)） |
| `internal/bench/` | 零凭据公开微基准（见 [internal/bench/README.md](internal/bench/README.md)） |
| `tests/integration/` | 12 个跨包端到端契约与恢复集成测试套件 |
| `golden/runtime/` | 架构依赖 DAG、ADR-0006 机械守卫注册表、段龄折叠金样与验收场景合同 |
| `openspec/` | 定长架构拓扑基线 `topology.json` 与变更折叠纪律（见 [openspec/AGENTS.md](openspec/AGENTS.md)） |
| `scripts/` | 统一静态 Lint、三模块竞态门禁、`codetools`、`comment_policy` 与预检脚本 |
| `docs/` | [ARCHITECTURE.md](docs/ARCHITECTURE.md)、[LINT_AND_CI.md](docs/LINT_AND_CI.md) 与架构裁决档案 `docs/adr/0001..0010.md` |

## 架构裁决记录（ADR）

| 编号 | 主题 | 当前状态 |
|---|---|---|
| [0001](docs/adr/0001-dev-reverse-sync.md) | `dev` 分支反向同步纪律 | accepted |
| [0002](docs/adr/0002-delivery-obligations-as-chain-facts.md) | 交付义务作为链上事实 | accepted |
| [0003](docs/adr/0003-meditation-trigger-is-a-state-machine.md) | 冥想触发是状态机 | accepted |
| [0004](docs/adr/0004-feature-mounting-is-a-plugin-registry.md) | 特性挂载是插件注册表 | accepted（启动期静态语义） |
| [0005](docs/adr/0005-reflection-subject-is-the-host-itself.md) | 反思对象是宿主自身 | accepted |
| [0006](docs/adr/0006-three-hooks-is-the-core-iteration-principle.md) | 三挂点是核心迭代原则 | accepted |
| [0007](docs/adr/0007-generation-scoped-runtime-plugin-lifecycle.md) | 运行期代际插件生命周期 | superseded by ADR-0008 |
| [0008](docs/adr/0008-static-assembly-and-uniform-contracts.md) | 静态装配与统一度量衡契约 | accepted |
| [0009](docs/adr/0009-feature-endpoint-and-pure-three-hooks.md) | 特性终点收敛与纯三挂点闭合 | accepted（重型内置状态机条款由 ADR-0010 取代） |
| [0010](docs/adr/0010-minimal-open-kernel.md) | 极简开放内核与有所接受的能力护栏 | accepted（当前主线基线） |

## 构建、验证与 CI

本地门禁与 `.github/workflows/ci.yml` 共用同一套脚本入口（Python 检查器仅依赖标准库）：

```bash
# 静态与架构契约门禁（三模块 gofmt / verify / build / vet、注释策略、ADR 守卫、架构 DAG 与 CI 契约）
bash scripts/lint.sh

# 三模块全量数据竞争测试（根模块 + examples/cli-host + examples/wechat-bot + GOMAXPROCS=1 调度地板）
bash scripts/gates/race_check.sh

# 提交前五阶段完整预检（等价 CI 主链路：lint + race + smoke + tracked-hygiene）
bash scripts/preflight.sh

# 可选：启用仓库自带 pre-commit 钩子
git config core.hooksPath scripts/hooks
```

## 许可

见 [LICENSE](LICENSE)。
