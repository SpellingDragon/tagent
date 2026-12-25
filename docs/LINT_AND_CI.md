# tagent Lint 与 CI 契约

本仓库本地门禁与 GitHub Actions CI 共用同一套脚本入口，不维护双份规则，也不设历史违规基线棘轮（详见 [ADR-0008](adr/0008-static-assembly-and-uniform-contracts.md) 与 [ADR-0010](adr/0010-minimal-open-kernel.md)）。所有 Python 检查器仅使用标准库，可在任意开发机与干净 CI Runner 上确定性复现。

## 1. 本地常用命令

```bash
# 全量静态与架构契约门禁（支持 --only 单独运行指定类别）
bash scripts/lint.sh
bash scripts/lint.sh --only fmt        # 三模块 gofmt 格式检查
bash scripts/lint.sh --only build      # 三模块 go mod verify + go build
bash scripts/lint.sh --only vet        # 三模块 go vet
bash scripts/lint.sh --only policy     # comment_policy、scripts 单测、事件前缀扫描、测试命名卫生
bash scripts/lint.sh --only guards     # ADR-0006/0008/0010 机械守卫及其正反自测
bash scripts/lint.sh --only contracts  # 包依赖 DAG 与事件直接调用归属面核验
bash scripts/lint.sh --only ci         # GitHub Actions CI 工作流契约自测

# 三模块数据竞争验证（含根模块 12 个集成测试包、cli-host、wechat-bot 与 GOMAXPROCS=1 调度地板）
bash scripts/gates/race_check.sh
bash scripts/gates/race_check.sh --module root|cli-host|wechat-bot

# 提交前五阶段完整预检（等价 CI 主链路）
bash scripts/preflight.sh
bash scripts/preflight.sh --skip-smoke --skip-hygiene

# 查看 go.mod 中登记的第三方 replace 依赖说明（仅提示，恒退出 0）
bash scripts/gates/check_dependency_debt.sh

# 可选：启用仓库自带 pre-commit 钩子
git config core.hooksPath scripts/hooks
```

## 2. 静态门禁矩阵（`scripts/gates/lint.sh`）

| 类别 | 检查器 / 工具 | 真源注册表 | 守护的不变量 |
|---|---|---|---|
| `fmt` / `build` / `vet` | `gofmt`、`go mod verify`、`go build`、`go vet` | 三个模块的 `go.mod` / `go.sum` | 根模块、`examples/cli-host` 与 `examples/wechat-bot` 全部格式规范、依赖校验完整、编译通过且无 `vet` 告警 |
| `policy` | `scripts/comment_policy` | 零基线（强制 `0 finding(s)`） | 注释不留过程流水账、变更单坐标或废弃叙事；规则集自身附带完整单测 |
| `policy` | `scripts/codetools`（`name-check`、`tracked-hygiene`、`commit-scope`） | `scripts/codetools/*.go` | 禁止批次编号测试名；禁止提交空文件、运行期产物、未登记顶层目录与被忽略规则遮蔽的已跟踪文件；`docs` 标题提交禁止夹带代码路径 |
| `policy` | 事件体前缀解析扫描、`check_vocabulary_alignment.py` | 生产 Go 源码与 API 文档 | 生产代码禁止对 `.Content`/`.Summary`/`Meta[` 做字符串前缀协议解析；禁用退役术语回流 |
| `guards` | `check_feature_boundary.py` | `api/config/decode.go`、`golden/runtime/assembly_symbols.json` | ADR-0006：`runtime/` 生产代码不得出现业务特性分支 |
| `guards` | `check_schema_allowlist.py` | `golden/runtime/schema_allowlist.json` | ADR-0006 / ADR-0010：Agent 配置仅允许通用配置节，特性专属参数统一归入 `plugins[].with` |
| `guards` | `check_assembly_symbols.py` | `golden/runtime/assembly_symbols.json` | ADR-0006 / ADR-0010：`assembly/` 禁止新增特性专属 `resolve*`/`validate*`/`*Port`/`*Resolver`、私有 `*Binder` 接口、特性专属挂载函数或私有模块/钩子后门 |
| `guards` | `check_durable_truth_registry.py` | `golden/runtime/durable_truth.json` | ADR-0006 / ADR-0010：持久存储与键前缀必须登记在唯一真相表中，禁止私设旁路持久账本 |
| `guards` | `check_plugin_mounting.py` | `golden/runtime/plugin_mounts.json`、`architecture.json` | ADR-0006 / ADR-0010：标准模块集合仅在 `assembly/modules.go` 登记，全部经公开 `ModuleEnv` 与 `plugins:` 平权挂载 |
| `guards` | `check_dead_producers.py` | `golden/runtime/dead_producers.json` | 产品包不存在无生产消费方的悬空函数或导出符号（`*_test.go` 不计入生产消费方，过期豁免直接判红） |
| `guards` | `test_race_check.sh`、`test_verify_restart_prefix.py` | 内置正反样例 | 保证竞态门禁与重启前缀校验器不会将编译失败、零匹配空跑或截断误判为通过 |
| `contracts` | `check_runtime_architecture.py` | `golden/runtime/architecture.json` | 核验一方产品包全量登记、包间依赖 DAG 无环、无越界 import 且无陈旧空闲 allow 边 |
| `contracts` | `codetools event-ownership --check` | `golden/runtime/architecture.json`（`event_ownership`） | 基于 `go/types` 对象身份核验冻结核心符号的直接调用归属面 |
| `ci` | `test_ci_workflows.py` | `.github/workflows/ci.yml` | 防止多套工作流回流、必跑任务被加路径跳过条件或 `ci-required` 聚合门失效 |

### ADR-0006 突破登记协议

若确需突破三挂点或新增持久真相面，须同时满足三项条件：

1. 新增 ADR 论证现有公开契约无法承载该需求；
2. 获得明确架构裁定依据；
3. 在对应 `golden/runtime/*.json` 注册表登记条目并填写 `reason`、`adr`、`user_ruling` 与 `review_by`（当前架构守卫注册表均为零例外；任何过期或不匹配代码的例外条目会被门禁直接判红）。

## 3. GitHub Actions CI（`.github/workflows/ci.yml`）

仓库仅保留**单一权威工作流** `.github/workflows/ci.yml`，在 `push`（`main`、`dev`）、`pull_request` 与 `workflow_dispatch` 上触发。同一 PR 的过时提交自动取消（`cancel-in-progress: true`），主干推送与手动触发永不中途取消；所有必跑任务不设 `paths` 过滤、不设任务级跳过条件、不设 `continue-on-error`。

| Job | 触发条件 | 职责 |
|---|---|---|
| `lint` | 每次 Push / PR | 运行 `bash scripts/lint.sh`、`go run ./scripts/codetools tracked-hygiene` 与轨迹转换脚本自测 |
| `test-race` | 每次 Push / PR | 安装 `tmux`，运行 `bash scripts/gates/race_check.sh` 覆盖全部三个 Go 模块与 12 个集成测试包，并以 `GOMAXPROCS=1` 复跑 `tests/integration/execution` 与 `assembly` 调度地板验证 |
| `smoke-symptoms` | 每次 Push / PR | 安装 `tmux`，运行 `examples/wechat-bot` 下的 `-tags smoke` 用户体感症状锚（`^TestLocalSmokeSymptom`），拒绝任何 `--- SKIP` 或零匹配空跑 |
| `soak` | 手动 `workflow_dispatch`（`run_soak=true`） | 运行 `tests/integration/host` 的 `TestSoakContinuity`（30 轮写 → 折叠 → 召回 → 重启连续性长跑） |
| `ci-required` | `if: always()`，依赖 `[lint, test-race, smoke-symptoms]` | 分支保护唯一必需状态检查，核验三个上游必跑任务全部为 `success` |

## 4. `golden/runtime/` 真源注册表

| 文件 | 消费方 | 用途 |
|---|---|---|
| `architecture.json` | `check_runtime_architecture.py`、`check_plugin_mounting.py`、`codetools event-ownership` | 一方产品包白名单、包间允许依赖 DAG、模块注册表定位与事件调用归属表 |
| `schema_allowlist.json` | `check_schema_allowlist.py` | Agent 配置通用节白名单与受审例外表（当前零例外） |
| `assembly_symbols.json` | `check_assembly_symbols.py`、`check_feature_boundary.py` | 组合根特性路径符号守卫与受审例外表（当前零例外） |
| `durable_truth.json` | `check_durable_truth_registry.py` | 持久存储与键前缀唯一真相登记表 |
| `plugin_mounts.json` | `check_plugin_mounting.py` | 模块挂载受审例外表（当前零例外） |
| `dead_producers.json` | `check_dead_producers.py` | 死生产者扫描范围与公开外部宿主/SDK 入口豁免表 |
| `fold_plan_golden.json`、`fold_contract.json` | `memory/replay/age_segments_test.go` | 段龄折叠计划逐字段金样与契约参数 |
| `scenarios.json` | `tests/integration/acceptance/scenario_contract.go` | 端到端验收场景合同（加载期以 Go AST 核验测试包与测试函数真实存在） |
