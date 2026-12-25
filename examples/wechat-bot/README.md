# tagent WeChat Bot — 多 Agent 常驻微信宿主

独立 Go module 生产级常驻微信助手宿主，完整演示如何基于静态组合根入口 `assembly.Boot` 装配多 Agent 静态委派、参数化 `plugins:` 模块、单层帧日志 `FactStore` 持久化、宿主机 OS 账号边界以及真实消息通道（入站去重、附件/长文本落盘、事件驱动审批推送、工作区安全文件外发与重启恢复通报）。

> 远端服务器部署指南（裸机 `systemd` 与容器）见 [deploy/README.md](deploy/README.md)；内核架构与门禁契约见 [../../docs/ARCHITECTURE.md](../../docs/ARCHITECTURE.md)、[../../docs/LINT_AND_CI.md](../../docs/LINT_AND_CI.md) 与 [../../docs/adr/0010-minimal-open-kernel.md](../../docs/adr/0010-minimal-open-kernel.md)。

## 快速开始

需要 Go `>= 1.24.1` 与 `tmux`（`action` 子 Agent 的 `exec` 工具与 `-tags smoke` 烟雾测试依赖），并在 `.env` 中配置 `tagent.yaml` 引用的 Provider API Key（如 `ZAI_API_KEY`、`DEEPSEEK_API_KEY`）。

```bash
cd examples/wechat-bot
./wizard.sh    # 依赖检查 → 生成 .env（chmod 600）→ 初始化运行目录 → 连通性自检
./run.sh       # 前台启动（执行 ./run.sh --help 查看构建、后台与 systemd 辅助命令）
```

## 静态装配与配置纪律

- **一次性 strict 启动**：`main.go` 调用 `assembly.Boot(path, app.options()...)` 按 `api/config` strict 规则解码 `tagent.yaml`。任何未知字段、缺失的声明提示词文件或缺失的 `skill_dirs` 均在创建工作目录前直接拒启。
- **排空重启换配置**：运行期不设热重载或文件监听；修改 `tagent.yaml`、`.env` 或提示词文件后，通过 `./run.sh restart` 或 `systemctl restart tagent-wechat` 触发两阶段优雅排空重启生效。
- **平权 `plugins:` 挂载**：`approval`、`meditation`、`compress`、`rl` 等模块统一在顶层或 Agent 级 `plugins:` 节声明并经 `with:` 传参（例如 `compress` 的 `compress_threshold` / `keep_recent_tasks`，`rl` 的 `output_dir`，见 `tagent.yaml` 与 `tagent.rl.yaml`）。
- **单层帧日志存储**：`memory.type: journal` 在 `.wechat-config/data/` 下按 `framework/` 与 `sessions/<agent>/<session>/` 维护只追加帧日志 `active.log` 与派生检查点 `checkpoint.json`；若指向不兼容旧布局，启动以 `durable.ErrJournalLegacyLayout` 具名拒启且不篡改原目录。

## 多 Agent 编排拓扑（`tagent.yaml`）

| Agent | 职责定位 | 授权工具面与隔离基准 |
|---|---|---|
| `tagent` | 入口主 Agent：受理用户会话、编排异步子任务、汇聚回复 | 静态委派 `knowledge`、`recall`、`plan`、`action`；挂载 `meditation` 与 `compress` |
| `knowledge` | 只读知识研究、技能发现与 MCP 元数据检索 | `skill_search`、`skill_load`、`read_file`（`file.base_dir: .`）、`mcp_discover` |
| `recall` | 跨会话历史记忆检索与原文按块回读 | `recall_query`、`recall_get`、`recall_recent`（受 `read_namespaces` 约束） |
| `action` | 文件增删改查、托管终端命令与外部 MCP 调用执行 | 文件 7 工具（锚定 `file.base_dir`）、`exec_run`/`exec_release`（支持 `exec.user` OS 账号绑定）、`mcp_call` |
| `plan` | 复杂任务拆解与工作计划管理 | `spec` 与文件工具集（锚定 `file.base_dir`） |

## 消息、审批与外发安全链路

1. **入站去重与严格审批指令**：顶层 `plugins:` 启用 `approval` 后，宿主通过 `gateway.BindManager(host.Approvals())` 绑定唯一审批账本并订阅 `OnPending` 事件回调，将挂起审批实时推送给 `app.wechat.approvers` 白名单审批人（冷启动未决单由 `NotifyPending` 补推）。入站消息先经 `host.Admit(DedupKey(msg))` 去重，再由 `approvalGateway.Resolve` 匹配严格审批语法（裸审批词或 `<审批词> <单号>`；带自然语言从句的日常对话不误触发审批，正常进入聊天链路）。
2. **启动恢复通报**：进程恢复标记（`REINCARNATION_NOTICE` / `SYSTEM_ALERT`）构造幂等 `InvocationID` 经 `WakeNotice` 注入 `ops` 会话，仅在受理成功后归档标记文件，尾现场摘要通过 `HeadersOnly` 有界只读扫描生成。
3. **媒体与长文本落盘**：入站媒体附件与超长文本由 `wechat_files.go` 流式落盘至 `workspace_dir`，随后按显式 `{AgentID, SessionID}` 串行驱动 `host.Invoke`。
4. **出站分段与工作区外发边界**：助手文本回复经唯一出站通道分段投递；回复中引用的本地文件路径必须经 `filepath.EvalSymlinks` 真实路径核验严格位于 `workspace_dir` 目录树内（软链越界或目录外路径一律忽略），且硬性拒绝任何带可执行权限位或可执行扩展名（`.sh`、`.exe`、`.bin` 等）的文件外发。投递失败回执保存在有界内存队列中，随下一回合输入附带告知模型。

## 目录结构

| 路径 | 说明 |
|---|---|
| `main.go` | 宿主入口：加载配置 → 准备微信通道 → `assembly.Boot` → 绑定 `Approvals()` → 运行消息循环与信号优雅停机 |
| `wechat.go` | 会话路由、入站去重、会址级串行锁、有界回执缓冲与 `assembly.MessageSender` 实现 |
| `wechat_approval.go` | 事件驱动审批通知网关与严格审批口令解析 |
| `wechat_files.go` | 入站媒体/长文本落盘与出站 `workspace_dir` 真实路径边界 + 可执行文件拒发检查 |
| `wechat_notice.go` | 重启与告警标记幂等唤醒 |
| `tagent.yaml` / `tagent.rl.yaml` | 标准运行配置与启用 `rl` 单流 JSONL 轨迹采集的配置基线 |
| `resources/prompts/` | 各 Agent 提示词与工具描述文件（`USER.md.example` 为部署侧可选个人上下文模板） |
| `skills/` | 本地入库技能包集合 |
| `wizard.sh` / `run.sh` / `.env.example` | 交互初始化向导、构建运行脚本与环境变量模板 |
| `deploy/`、`Dockerfile`、`docker-compose.yml`、`entrypoint.sh` | 裸机 `systemd` 服务单元、部署手册与容器镜像构建资产 |
| `*_test.go` | 宿主单元/竞态测试与 `-tags smoke` 用户体感症状锚测试 |

运行期目录（`.env`、`.wechat-config/`、`.wechat-context-tokens/`、`workspace/`、`.tagent-workspace/`、`data/`、`logs/` 与编译产物 `wechat-bot`）均已由 `.gitignore` 排除，不进入版本库。

## 本地验证

```bash
# 单元与数据竞争测试
go test -race -count=1 ./...

# 用户体感症状烟雾测试（CI 必跑，需安装 tmux）
go test -tags smoke -run '^TestLocalSmokeSymptom' -count=1 -v .

# 静态编译检查
CGO_ENABLED=0 go build ./...
```
