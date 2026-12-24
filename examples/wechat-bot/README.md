# tagent WeChat Bot — 完整宿主示例

独立 Go module 常驻微信机器人宿主，演示如何通过静态组合根入口 `assembly.Boot` 装配多 Agent 编排、参数化 `plugins:` 模块、单层 `FactStore` 持久化与真实消息通道（入站去重、媒体/长文本落盘、显式会址投递、审批闸与重启恢复通报）。

> 部署指南（裸机 systemd / 容器）见 [deploy/README.md](deploy/README.md)；核心架构与 Lint/CI 契约见 [../../docs/ARCHITECTURE.md](../../docs/ARCHITECTURE.md)、[../../docs/LINT_AND_CI.md](../../docs/LINT_AND_CI.md)、[../../docs/adr/0008-static-assembly-and-uniform-contracts.md](../../docs/adr/0008-static-assembly-and-uniform-contracts.md) 与 [../../docs/adr/0010-minimal-open-kernel.md](../../docs/adr/0010-minimal-open-kernel.md)。

## 快速开始

```bash
cd examples/wechat-bot
./wizard.sh    # 环境检查 → 写入 .env（chmod 600）→ 运行目录初始化 → 连通性检查
./run.sh       # 前台启动（./run.sh --help 查看全部命令）
```

需要 Go `>= 1.24.1`（以及 `tmux` 用于 `exec` 异步工具与烟雾测试），并在 `.env` 中配置 `tagent.yaml` 所引用的模型 provider 密钥（如 `ZAI_API_KEY`、`DEEPSEEK_API_KEY`）。

## 静态装配与配置纪律（ADR-0008 / ADR-0010）

- **一次性静态启动**：`main.go` 经 `assembly.Boot(path, app.options()...)` 按 `api/config` strict 规则解码 `tagent.yaml` 并构建不可变绑定表；未知配置键或已退场键（如 `reload`、`config_watch`、`archive`、`retention_windows`、Agent 顶层 `compress_threshold`/`keep_recent_tasks`）在创建工作目录前直接拒启。
- **配置变更方式**：不再提供运行期热更新或文件监听；修改 `tagent.yaml`（含 `plugins:` 中 `compress` 的 `with.compress_threshold`/`with.keep_recent_tasks`）或提示词后，通过 `./run.sh restart` / `systemctl restart tagent-wechat` 优雅排空重启生效。
- **参数化插件挂载**：能力模块（如 `approval`、`delivery`、`compress`、`governance`、`meditation`、`telemetry`、`rl`）统一在 `tagent.yaml` 的 `plugins:` 节声明并由 `assembly/modules.go` 统一注册表解析；其中 `compress` 经 `with` 接收 `compress_threshold` / `keep_recent_tasks`，`rl` 经 `with.output_dir` 写单流追加 JSONL。
- **单层持久存储**：数据根目录使用 `memory/ledger` 单一追加帧日志 `FactStore`（每个 Scope 目录 `framework/` 与 `sessions/<agent>/<session>/` 下持 `active.log` 权威帧日志与 `checkpoint.json` 派生检查点）；如指向旧版共享日志布局，启动会以 `ledger.ErrJournalLegacyLayout` 具名拒绝，请配置全新数据目录。

## Agent 与工具编排（`tagent.yaml`）

| Agent | 角色 | 工具面 |
|---|---|---|
| `tagent` | 入口主 Agent：接收消息、编排委派、自动投递回复 | `{agent: <id>}` 委派（`knowledge`/`recall`/`plan`/`action`） |
| `knowledge` | 知识获取与检索 | `skill_search`、`skill_load`、`read_file`、`mcp_discover` |
| `recall` | 跨会话记忆召回 | `recall_query`、`recall_get`、`recall_recent` |
| `action` | 文件与命令执行 | 文件工具集、`exec`、`mcp_call` |
| `plan` | 计划拆解与规格管理 | `spec` + 文件工具集 |

## 治理审批与消息链路

1. **入站去重与审批**：顶层 `plugins:` 挂载 `approval` 后，宿主经 `host.Approvals()` 暴露唯一受围栏审批账本，应用侧通过 `gateway.BindManager(host.Approvals())` 绑定并订阅 `OnPending` 事件回调（不再读取已退场的 `app.wechat.approval_*` 双轨键，也不自建轮询器或第二份账本）。挂起审批落盘后通过事件驱动实时推送给 `app.wechat.approvers` 白名单审批人，冷启动恢复的挂起单由 `NotifyPending` 补推一次。入站消息先经 `host.Admit(DedupKey(msg))` 去重，再经 `approvalGateway.Resolve` 识别严格审批指令（单动词或 `<verb> <token>`，带尾随自然语言的日常短语按普通聊天继续路由）。
2. **启动恢复通知**：重启标记（`REINCARNATION_NOTICE` / `SYSTEM_ALERT`）直接构造稳定幂等 `InvocationID` 经 `WakeNotice` 驱动 `ops` 会话，仅在受理成功后重命名消费标记，尾现场块经 `HeadersOnly` 只读有界扫描获取。
3. **入站分类与落盘**：媒体附件与超长文本经 `wechat_files.go` 流式落盘到 `workspace_dir`，随后按显式会址加锁驱动 `host.Invoke`。
4. **出站交付**：未投递的 assistant 正文经唯一出站通路分段发送，文件候选经安全检查后投递（拒绝发送可执行文件）；投递失败回执由有界内存缓冲在下一回合附带注入。

## 目录结构

**入库源码与配置**：

| 路径 | 说明 |
|---|---|
| `main.go` | 宿主启动：加载应用配置 → 通道准备 → `assembly.Boot` → `gateway.BindManager(host.Approvals())` → 绑定微信运行循环 |
| `wechat.go` | 宿主运行态：去重、消息受理、会址串行化、有界内存回执、`assembly.MessageSender` 投递实现 |
| `wechat_files.go` / `wechat_approval.go` / `wechat_notice.go` | 附件/长文本落盘、事件驱动审批网关、启动标记直驱恢复通知 |
| `tagent.yaml` / `tagent.rl.yaml` | 主配置文件与 RL 采集参数基线（均遵循 strict schema） |
| `wizard.sh` / `run.sh` / `.env.example` | 初始化向导、运行控制脚本与环境变量模板 |
| `resources/prompts/` | 各 Agent 运行期提示词资产（`USER.md` 属部署侧个人文件不入库） |
| `deploy/`、`Dockerfile`、`docker-compose.yml`、`entrypoint.sh` | 裸机 systemd 单元模板与容器部署资产 |
| `skills/` | 入库技能目录 |
| `static_host_test.go`、`symptom_anchors_test.go`、`wechat_test.go`、`wechat_notice_test.go` | 静态宿主单测与 `-tags smoke` 用户体感症状锚 |

**运行期生成（由 `.gitignore` 忽略）**：`.env`、`.wechat-config/`、`.wechat-context-tokens/`、`workspace/`、`data/`、`logs/`、`.tagent-workspace/`、`wechat-bot`。

## 运行与测试

```bash
# 本地单测与竞态测试
go test -race -count=1 ./...

# 用户体感症状烟雾锚（CI 必跑，需安装 tmux）
go test -tags smoke -run '^TestLocalSmokeSymptom' -count=1 -v .

# 构建二进制
go build ./...
```

部署至远端服务器请参见 [deploy/README.md](deploy/README.md)。
