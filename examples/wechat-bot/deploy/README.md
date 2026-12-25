# tagent WeChat Bot · 裸机 systemd 与容器部署指南

面向单台 Linux 服务器长期常驻运行的部署与运维手册。裸机 `systemd` 形态无需 Docker 守护进程、内存开销低，并通过系统账号、只读根文件系统、`ReadWritePaths` 白名单与资源配额实现与 `docker-compose.yml` 对齐的宿主隔离。

> 配套服务单元模板：`deploy/tagent-wechat.service`（亦可执行 `./run.sh systemd` 查看速查提示）。宿主架构与配置说明见 [../README.md](../README.md) 与 [../../../docs/ARCHITECTURE.md](../../../docs/ARCHITECTURE.md)。

---

## 一、部署拓扑

```mermaid
graph LR
    subgraph Server["Linux 服务器 (systemd)"]
        UNIT["tagent-wechat.service<br/>Restart=always / SIGTERM 两阶段排空"] --> BIN["wechat-bot 静态二进制"]
        BIN -->|EnvironmentFile| ENV[".env (chmod 600, Provider API Keys)"]
        BIN -->|WorkingDirectory| DATA["部署目录 (ReadWritePaths 白名单)"]
    end
    JOURNAL["journald<br/>journalctl -u tagent-wechat"] -.采集标准输出日志.- UNIT
    DATA --> STORE[".wechat-config/data 单层 FactStore (framework / sessions) 与登录态"]
```

宿主进程不开启进程内 HTTP 监听端口，运维存活检查与排障统一通过 `systemctl status tagent-wechat` 与 `journalctl -u tagent-wechat` 完成。

---

## 二、前置依赖

| 依赖 | 必需性 | 用途 | 安装参考（Debian / Ubuntu） |
|---|---|---|---|
| **Go >= 1.24.1** | 硬性（构建期） | 编译 `wechat-bot` 静态二进制 | 官方发行包（https://go.dev/dl/）；安装后执行 `go version` 确认 `>= 1.24.1` |
| **tmux** | 硬性（运行期） | `action` 子 Agent 的 `exec_run` / `exec_release` 托管终端会话 | `sudo apt install tmux` |
| **curl** | 可选 | `./wizard.sh` 初始化阶段连通性探测 | `sudo apt install curl` |
| **Node.js 20/22 + openspec** | 可选 | `plan` 子 Agent 的 `spec` 工具与部分 Node 技能脚本 | `sudo apt install nodejs` + `npm i -g @fission-ai/openspec` |

> 持久化存储由内置 `memory/ledger` 单层帧日志 `FactStore` 直接承载，无需额外部署外部数据库进程。

---

## 三、裸机 systemd 标准部署步骤

以下约定部署工作目录为 `/opt/tagent/repo/examples/wechat-bot`（若拷贝至 `/opt/tagent/wechat-bot`，直接对应该路径；若路径不同，在步骤 4 替换 `tagent-wechat.service` 中的工作目录与二进制路径）：

```bash
# 1) 获取仓库源码（examples/wechat-bot/go.mod 通过 replace 引用主仓根模块）
sudo mkdir -p /opt/tagent && sudo chown "$USER" /opt/tagent
git clone <your-tagent-repo-url> /opt/tagent/repo
cd /opt/tagent/repo/examples/wechat-bot

# 2) 运行初始化向导（检查依赖 → 录入密钥生成 chmod 600 的 .env → 初始化运行目录 → 连通性检查）
./wizard.sh

# 3) 构建纯静态二进制
CGO_ENABLED=0 ./run.sh build

# 4) 创建专用无登录系统账号与隔离 HOME 目录
sudo useradd -r -s /usr/sbin/nologin tagent 2>/dev/null || true
mkdir -p .home

# 5) 安装 systemd 单元（若部署路径非 /opt/tagent/wechat-bot，请同步替换单元内路径）
sudo cp deploy/tagent-wechat.service /etc/systemd/system/tagent-wechat.service
sudo sed -i "s#/opt/tagent/wechat-bot#$(pwd)#g" /etc/systemd/system/tagent-wechat.service
sudo chmod 644 /etc/systemd/system/tagent-wechat.service

# 6) 移交目录属主并启用服务
sudo chown -R tagent:tagent "$(pwd)"
sudo systemctl daemon-reload
sudo systemctl enable --now tagent-wechat
```

启动后核验：

```bash
systemctl status tagent-wechat
journalctl -u tagent-wechat -n 50
```

---

## 四、数据目录与备份策略

在 `ProtectSystem=strict` 下，仅 `ReadWritePaths` 显式列出的运行期子目录可写：

| 路径 | 存储内容 | 备份级别 |
|---|---|---|
| `.wechat-config/` | 微信登录态、消息去重 `seen.json` 与 `.wechat-config/data/` 单层 `FactStore`（`framework/` 与 `sessions/` 下的 `active.log` 和 `checkpoint.json`） | 核心必备 |
| `openspec/` | `plan` 子 Agent 计划文件目录（按 `file.base_dir` 锚定） | 可选 |
| `data/` | 启用 `rl` 插件时的单流 JSONL 轨迹文件（如 `attempts.jsonl`） | 可选 |
| `.home/` | 服务进程隔离 `HOME` 目录 | 可选 |
| `workspace/`、`.tagent-workspace/` | 微信入站附件与长文本落盘、可外发工作区文件 | 临时可清理 |

备份核心状态：

```bash
sudo -u tagent tar czf "tagent-backup-$(date +%F).tgz" .wechat-config
```

### 部署侧个人上下文 `USER.md`

`tagent.yaml` 默认仅引用随仓库分发的 `AGENTS.md` 与 `SOUL.md`。如需注入个人偏好上下文，可复制模板并显式登记：

```bash
cp resources/prompts/USER.md.example resources/prompts/USER.md
```

编辑 `USER.md` 后，将其加入 `tagent.yaml` 中 `agents.tagent.system_prompt.files` 并重启服务（凡列入 `system_prompt.files` 的文件在启动期强制校验可读，缺失即拒启）。

---

## 五、日常运维与静态配置更新

| 操作 | 命令 |
|---|---|
| 启动 / 停止 / 重启 | `sudo systemctl start\|stop\|restart tagent-wechat` |
| 开启 / 关闭开机自启 | `sudo systemctl enable\|disable tagent-wechat` |
| 实时跟踪日志 | `journalctl -u tagent-wechat -f` |
| 查看最近 200 行日志 | `journalctl -u tagent-wechat -n 200` |

**版本升级与配置变更**：`tagent.yaml`、`.env`、提示词与技能目录均在 `assembly.Boot` 启动期一次性静态装载；拉取新代码或修改配置后，通过重新编译（如涉及代码）与 `systemctl restart` 触发优雅排空重启：

```bash
cd /opt/tagent/repo/examples/wechat-bot && git pull
sudo -u tagent CGO_ENABLED=0 ./run.sh build
sudo systemctl restart tagent-wechat
```

---

## 六、安全加固与跨账号 `exec.user` 配置

`deploy/tagent-wechat.service` 默认面向**单账号最小权限运行**：

- `User=tagent`（非 root）、`NoNewPrivileges=true`、`RestrictSUIDSGID=true`、`ProtectHome=true`；
- `ProtectSystem=strict` + `ReadWritePaths` 白名单（根文件系统只读）；
- `PrivateTmp=true`、`ProtectKernelTunables=true`、`ProtectKernelModules=true`、`ProtectControlGroups=true`；
- 资源配额：`TasksMax=256`、`MemoryMax=1G`、`LimitNOFILE=65536`；
- 密钥仅经 `chmod 600` 的 `EnvironmentFile=.env` 注入，不写入 `tagent.yaml` 或命令行参数；
- 单元文件所有注释均独立成行（杜绝 `systemd` 行内注释导致指令解析静默失效）。

### 启用跨 OS 账号隔离（`agents[*].exec.user`）

当为 `action` 等 Agent 配置 `exec.user: <target-user>` 将命令执行隔离到独立宿主机 OS 账号时：

- 非 root 宿主（`User=tagent`）下，`tool/exec` 通过清洗环境后的 `sudo -n -H -u <target-user> -- tmux ...` 拉起目标账号会话；若切换失败将严格 fail-closed 返回 `ErrExecUserUnavailable`，绝不回退为宿主自身账号。
- Linux 内核开启 `NoNewPrivileges=true`（`PR_SET_NO_NEW_PRIVS`）时会拦截 `sudo` 的 setuid 提权。如需启用跨账号 `exec.user`，请按需选择以下任一部署方案：
  1. **非 root 宿主 + 最小化 `sudoers`**：在 `tagent-wechat.service` 中移除 `NoNewPrivileges=true` 与 `RestrictSUIDSGID=true`，并在 `/etc/sudoers.d/tagent` 中仅授权 `tagent` 免密以 `<target-user>` 执行 `/usr/bin/tmux`；
  2. **root 宿主直接降权**：以 `root` 启动宿主进程，由 `tool/exec` 在衍生子进程时直接通过 `SysProcAttr.Credential` 切换至 `<target-user>` UID/GID（无需经过 `sudo`）。

---

## 七、常见故障排查

| 现象 | 排查与修复 |
|---|---|
| 启动即退出，日志提示目录无写权限 | 检查部署目录属主是否为 `tagent:tagent`，并核对 `tagent-wechat.service` 中 `ReadWritePaths` 路径与实际路径一致 |
| 启动报 `ZAI_API_KEY` / `DEEPSEEK_API_KEY` 未设置 | 确认部署目录下 `.env` 存在、权限为 `600`，且 `EnvironmentFile` 路径正确 |
| 启动报 `durable.ErrJournalLegacyLayout` | 数据目录包含已退役的旧版日志结构；请将 `memory.path` 指向全新空目录 |
| 启动报声明的提示词或 `skill_dirs` 不可读 | 核对 `prompt_dir`、`system_prompt.files` 与 `skill_dirs` 中的相对路径是否真实存在且对 `tagent` 用户可读 |
| `exec_run` 报 `tmux` 未找到或 exit 127 | 安装 `tmux`，并确认 `tagent-wechat.service` 的 `Environment=PATH=...` 覆盖工具所在目录 |
| 启用 `exec.user` 后报 `no new privileges` 或 `sudo` 拒绝 | 对照第六节移除 `NoNewPrivileges=true` / `RestrictSUIDSGID=true` 并配置精确 `sudoers`，或改用 `SysProcAttr.Credential` 降权方案 |
| 运行中被 `SIGKILL` 重启（OOM） | `journalctl -u tagent-wechat` 确认触发 `MemoryMax=1G` 后，按主机规格上调 `MemoryMax` 并执行 `systemctl daemon-reload && systemctl restart tagent-wechat` |

---

## 八、容器化部署形态

若服务器已有容器编排环境，也可直接使用 `examples/wechat-bot/Dockerfile` 与 `docker-compose.yml` 部署。容器形态与裸机 `systemd` 共用同一份 `tagent.yaml` 与 `.env`，探活与日志采集同样基于容器进程状态与标准输出日志（`docker compose ps` / `docker compose logs -f`）。
