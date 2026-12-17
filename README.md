# tagent

事件驱动的 Go Agent 框架：以事件管线连接输入、任务、工具、记忆与宿主，支持可恢复的长期工作。

## 架构导览

- `api/`：稳定契约词汇（事件、模型、配置声明、插件协议、持久事实接口）。
- `assembly/`：静态组合根，启动期装配一次并构建不可变只读绑定。
- `runtime/`：执行内核（agent、task、state、query、checkpoint、compress、delivery）。
- `memory/`：持久事实、原文存储、检索与回放。
- `features/`：可选特性（telemetry、governance、meditation、rl）。
- `tool/`：工具实现（exec、file、mcp、recall、spec）。
- `cli/`：宿主命令壳（`invoke` / `query` / `start`）。
- `examples/`：独立宿主示例（`cli-host`、`wechat-bot`）。
- `docs/adr/`：架构裁决记录，唯一长期文档真源。
- `golden/runtime/`：架构政策与运行时契约登记。

## 架构真源

长期文档仅保留 `docs/adr/0001..0008.md`：

- `0002` 交付义务作为链上事实
- `0003` 冥想触发是状态机
- `0004` 特性挂载是插件注册表
- `0005` 反思对象是宿主自身
- `0006` 三挂点是核心迭代原则
- `0008` 静态装配与统一度量衡契约（废止 ADR-0007，退回 ADR-0004 静态装配）

配置变更通过进程级优雅排空重启生效。

## 构建与验证

```bash
gofmt -l . examples/wechat-bot examples/cli-host
go build ./...
go test ./...
(cd examples/cli-host && go build ./... && go test ./...)
(cd examples/wechat-bot && go build ./... && go test ./...)
bash scripts/lint.sh
```

## 宿主入口

- `examples/cli-host`：无凭据可运行的最小宿主。
- `examples/wechat-bot`：完整工具与渠道装配示例。
- `cli.NewCLI` / `(*cli.CLI).Main`：宿主命令壳入口。

## 许可

见 `LICENSE`。
