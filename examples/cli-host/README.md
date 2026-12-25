# tagent CLI Host — 最小命令行宿主示例

独立 Go module 命令行宿主示例：从命令行参数或 `stdin` 读取输入，经 `assembly.Assemble` 静态装配内核、调用 `Run.Invoke` 驱动显式会话，并将新增助手回复输出到 `stdout`。默认使用内置 `mock` 模型，**零外部凭据即可完整跑通装配、执行、持久化与优雅关闭链路**；通过参数或环境变量可无缝切换至任意 OpenAI 兼容模型端点。

## 快速开始

需要 Go `>= 1.24.1`。

```bash
cd examples/cli-host

# 单次模式（零凭据 mock 模型）
go run . -c "hello"
# 输出: mock reply: hello

# 交互式 REPL（提示符写向 stderr，回复写向 stdout，支持管道输入；/exit 或 Ctrl-D 退出）
go run .
printf 'first turn\nsecond turn\n' | go run .

# 开启本地单层帧日志持久化（重启后自动接续同一会话历史）
go run . -data /tmp/tagent-cli-data -c "hello durable world"
```

## 装配与执行链路

`cli-host` 展示不依赖 YAML 配置文件、直接以 Go 代码嵌入 `assembly.Assemble` 的最小宿主形态：

```text
flags / env
   │
   ▼
parseFlags ──► newNativeModel（内置 mock 或 OpenAI 兼容模型）
   │
   ▼
config.Declaration + assembly.NativeAgent
   │
   ▼
assembly.Assemble(ctx, decl, natives, opts...)   ← 启动期一次性静态装配
   │
   ▼
Run.Invoke(ctx, InvokeRequest{Address, Input})   ← 显式 {AgentID, SessionID} 驱动回合
   │
   ▼
Run.SessionFacts(addr) ──► stdout                ← 直接读取已提交链上事实，不维护双份转录
   │
   ▼
Run.Close(ctx, agent.CloseRequest{...}) ──► store.Close()（有界排空后释放存储写锁）
```

- **单次静态装配**：进程启动时构建一次 `*assembly.Run`，不设热重载或后台轮询器。
- **开放端口注入**：静态组合根支持 `assembly.WithFactStore(store)`、`assembly.WithStorage(cfg)`、`assembly.WithMemoryIndex(idx)` 与 `assembly.WithModules(mods...)`。当传入 `-data <dir>` 时，本示例通过 `ledger.OpenFactStore` 打开本地单层帧日志存储并经 `assembly.WithFactStore(store)` 注入（生产新代码推荐使用 `ledger.StorageJournal` 并按需开启 `WriteRights: true`；`cli-host` 亦兼容 `ledger.StorageLocalFile` 简写），在 `Run.Close` 排空完成后由宿主显式关闭存储以释放目录排他写锁。

## 与 `examples/wechat-bot` 的定位对比

| 维度 | `examples/cli-host` | `examples/wechat-bot` |
|---|---|---|
| 传输形态 | `stdin` / `stdout` | 微信消息上行 + 分段文本与安全文件下行 |
| 凭据要求 | 零凭据（默认 `mock`） | 微信登录态 + 模型 Provider API Key |
| 装配入口 | `assembly.Assemble`（代码构造 `config.Declaration`） | `assembly.Boot`（`tagent.yaml` strict 解码 + `plugins:` 注册表） |
| 持久化 | 可选 `-data` 单层 `FactStore` | 多作用域单层 `FactStore` + 通道去重 + 会话级审批账本 |
| 工具与模块 | 最小无工具单 Agent 装配 | 5 Agent 静态委派、`file`/`exec`/`mcp`/`recall`/`knowledge`/`spec`、`approval`/`meditation`/`compress` |

## 命令行参数与环境变量

切换到真实 OpenAI 兼容模型：

```bash
export OPENAI_API_KEY=sk-...
go run . -model gpt-4o-mini -c "hello"

# 自定义兼容端点与密钥变量名
export MY_API_KEY=sk-...
go run . -model deepseek-chat \
  -base-url https://api.deepseek.com/v1 \
  -api-key-env MY_API_KEY \
  -c "hello"
```

| 参数 | 环境变量 | 默认值 | 说明 |
|---|---|---|---|
| `-c` | — | 空 | 单次输入文本；为空时进入 `stdin` 逐行交互模式 |
| `-data` | — | 空 | 本地单层 `FactStore` 持久化根目录；为空时使用内存存储 |
| `-model` | `TAGENT_MODEL` | `mock` | `mock` 走内置零凭据模型；其他名称启用 OpenAI 兼容客户端 |
| `-base-url` | `TAGENT_BASE_URL` | 空（OpenAI 默认端点） | 自定义 OpenAI 兼容 API 基础 URL |
| `-api-key-env` | `TAGENT_API_KEY_ENV` | `OPENAI_API_KEY` | 存放真实模型 API Key 的环境变量名 |
| `-agent` | — | `assistant` | 装配与调用的目标 `AgentID` |
| `-session` | `TAGENT_SESSION_ID` | `cli-session` | 会话 `SessionID` |
| `-timeout` | — | `2m` | 单次 `Run.Invoke` 超时上限 |

指定非 `mock` 模型但对应 API Key 环境变量未设置时，进程直接报具名错误退出（exit code 1），绝不静默回退到 `mock`。

## 测试

```bash
go test -race -count=1 ./...
```

`main_test.go` 在清空外部凭据的隔离环境下验证单次调用、REPL 多轮对话、缺密钥拒启、`-data` 跨重启帧日志恢复与写锁释放，以及通过 `assembly.WithFactStore` 注入自定义存储并读取 `runtime/query` 运行时快照。核心架构详见 [../../docs/ARCHITECTURE.md](../../docs/ARCHITECTURE.md)。
