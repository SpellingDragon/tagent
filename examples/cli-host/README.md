# tagent CLI Host — 最小命令行宿主示例

独立 Go module 命令行宿主：stdin 一行 → `assembly.Assemble` → `Run.Invoke` → stdout 一行回复。默认模型为内置 `mock`，**零凭据即可启动**；通过命令行参数或环境变量可切换到任意 OpenAI 兼容端点。

## 快速开始

需要 Go `>= 1.24.1`（与主仓 `go.mod` 一致）。

```bash
cd examples/cli-host
go run . -c "hello"              # 单次模式：输出 mock reply: hello
```

对话式 REPL（提示符写向 stderr，助手回复写向 stdout，便于管道重定向）：

```bash
go run .                         # 逐行输入；/exit 或 Ctrl-D 退出
printf 'hello\nsecond\n' | go run .
```

开启单层帧日志持久化（不传 `-data` 时事实仅保留在内存中）：

```bash
go run . -data /tmp/tagent-cli-data -c "hello"
```

## 架构与装配链路

本示例演示静态组合根的最小装配形态，直接调用唯一公共装配入口 `assembly.Assemble`（同时支持声明式本地存储 `assembly.WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, ...})` 与开放端口 `assembly.WithFactStore(store)` / `assembly.WithMemoryIndex(idx)`）：

```text
flags / env
   │
   ▼
parseFlags ──► newNativeModel（mock 或 OpenAI 兼容模型）
   │
   ▼
config.Declaration + assembly.NativeAgent
   │
   ▼
assembly.Assemble([WithFactStore | WithStorage | WithMemoryIndex]) ← 启动期一次性静态装配
   │
   ▼
Run.Invoke(InvokeRequest{显式 Address, Input})
   │
   ▼
Run.SessionFacts(addr) ──► stdout  ← 直接读取已提交事实，不维护第二份转录
   │
   ▼
Run.Close(ctx, agent.CloseRequest{...}) ──► store.Close()（释放外部持有写锁）
```

- 进程启动期装配一次 `*assembly.Run`，构建不可变绑定表；每次输入对应一次独立 invocation，携带显式 `{AgentID, SessionID}`。
- 静态组合根同时支持声明式本地存储 `assembly.WithStorage(ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: cfg.dataDir})` 与开放端口 `assembly.WithFactStore(store)` / `assembly.WithMemoryIndex(idx)`。本示例在传入 `-data` 时通过 `ledger.OpenFactStore(ctx, ledger.StorageConfig{Type: ledger.StorageLocalFile, Root: cfg.dataDir})` 打开单层 `FactStore` 帧日志并经 `assembly.WithFactStore(store)` 注入，并在 `Run.Close` 后由宿主显式关闭该 `FactStore` 以释放目录写锁。
- 不引入微信或 HTTP 传输依赖，通过独立 `go.mod` + `replace` 指向主仓。

## 与 `examples/wechat-bot` 的差异

| 维度 | `examples/cli-host` | `examples/wechat-bot` |
|---|---|---|
| 传输 | stdin / stdout | 微信消息上行 + 文本/文件下行 |
| 凭据 | **零凭据**（内置 mock） | 微信登录态 + LLM API Key |
| 入口 | `assembly.Assemble`（代码构造声明） | `assembly.Boot`（YAML strict 解码 + 插件注册表） |
| 持久化 | 可选 `-data`（单层 `FactStore`） | 生产级多作用域单层 `FactStore` + 审批/去重 |
| 工具与特性 | 最小无工具装配 | 多 Agent 委派、file/exec/mcp/recall/skill/spec、approval/governance 等模块 |

## 模型参数与环境变量

默认 `-model mock` 走内置 mock 模型，回显 `mock reply: <输入>`，不访问任何网络，但完整跑通 `Assemble → Loop → Invoke → SessionFacts` 链路。

切换到真实 OpenAI 兼容模型：

```bash
export OPENAI_API_KEY=sk-...
go run . -model gpt-4o-mini -c "hello"

# 自定义端点与密钥环境变量
go run . -model my-model \
  -base-url https://api.example.com/v1 \
  -api-key-env MY_API_KEY \
  -c "hello"
```

| 参数 / 环境变量 | 默认值 | 说明 |
|---|---|---|
| `-model` / `TAGENT_MODEL` | `mock` | `mock` 为零凭据路径；其他值使用真实 OpenAI 兼容模型 |
| `-base-url` / `TAGENT_BASE_URL` | 空（OpenAI 官方端点） | 自定义兼容端点 |
| `-api-key-env` / `TAGENT_API_KEY_ENV` | `OPENAI_API_KEY` | 保存 API Key 的环境变量名 |
| `-agent` | `assistant` | 本次装配的 agent 身份 |
| `-session` / `TAGENT_SESSION_ID` | `cli-session` | 会话身份 |
| `-data` | 空 | 单层 `local_file` `FactStore` 持久化根目录 |
| `-timeout` | `2m` | 单次 invocation 超时 |
| `-c` | 空 | 单次输入；为空时从 stdin 逐行读取 |

使用真实模型但对应环境变量缺失时，宿主以具名错误退出（exit 1），绝不静默降级为 mock。

## 测试

```bash
go test -race -count=1 ./...
```

`main_test.go` 在清空凭据环境后驱动端到端单次模式、缺密钥拒启、`-data` 跨两次启动的 `StorageLocalFile` 持久化与写锁释放，以及通过 `assembly.WithFactStore` 注入开放端口并读取精简 `runtime/query` 快照。详见 [../../docs/ARCHITECTURE.md](../../docs/ARCHITECTURE.md)。
