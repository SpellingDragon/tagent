# tagent Lint 与 CI 契约

本仓库的本地门禁与 GitHub Actions CI 共用同一套脚本入口，不维护两份规则，也不引入文档行数或代码形状计数棘轮（见 [ADR-0008](adr/0008-static-assembly-and-uniform-contracts.md) 与 [ADR-0010](adr/0010-minimal-open-kernel.md)）。

## 1. 常用本地命令

```bash
# 全量静态与契约门禁（支持 --only 单独运行某一类）
bash scripts/lint.sh
bash scripts/lint.sh --only fmt        # 三模块 gofmt
bash scripts/lint.sh --only build      # 三模块 go mod verify + go build
bash scripts/lint.sh --only vet        # 三模块 go vet
bash scripts/lint.sh --only policy     # comment_policy、scripts Go 单测、前缀解析与测试命名卫生
bash scripts/lint.sh --only guards     # ADR-0006/0008 机械守卫及其负例自测
bash scripts/lint.sh --only contracts  # 架构依赖 DAG、实现覆盖与事件归属冻结面
bash scripts/lint.sh --only ci         # GitHub Actions CI 工作流契约自测

# 全仓三模块数据竞争测试（含根模块 12 个集成测试包、cli-host 与 wechat-bot）
bash scripts/gates/race_check.sh
bash scripts/gates/race_check.sh --module root|cli-host|wechat-bot

# 本地完整提交前预检（等价 CI 主链路）
bash scripts/preflight.sh
bash scripts/preflight.sh --skip-smoke --skip-hygiene

# 查看 go.mod 中登记的第三方 replace 依赖债（仅提示，恒退出 0）
bash scripts/gates/check_dependency_debt.sh

# 可选：启用仓库自带 pre-commit 钩子
git config core.hooksPath scripts/hooks
```

## 2. Lint 门禁清单（`scripts/gates/lint.sh`）

所有 Python 检查器仅使用标准库，不依赖任何第三方 pip 包，可在任意机器与干净 CI runner 上一致运行。

| 类别 | 检查器 / 工具 | 真源注册表 | 守护的不变量 |
|---|---|---|---|
| `fmt` / `build` / `vet` | `gofmt`、`go mod verify`、`go build`、`go vet` | 三个 `go.mod` / `go.sum` | 根模块、`examples/cli-host` 与 `examples/wechat-bot` 全部格式规范、校验和完整、可编译无 vet 告警 |
| `policy` | `scripts/comment_policy` | 无历史基线棘轮（强制 0 findings） | 注释不留过程残留/废弃叙事/实现流水账；注释规则自身带完整单测 |
| `policy` | `scripts/codetools`（`name-check`、`tracked-hygiene` 等） | `scripts/codetools/hygiene.go` | 禁止批次编号测试名；禁止提交空文件、运行期产物、未登记顶层目录与被 `.gitignore` 屏蔽的 Go 源码 |
| `policy` | 事件体前缀解析扫描 | 生产 Go 源码 | 生产代码禁止对 `.Content`/`.Summary`/`Meta[` 使用 `HasPrefix`/`TrimPrefix`/`strings.Split` 做文本协议解析 |
| `guards` | `check_feature_boundary.py` | `api/config/decode.go`、`golden/runtime/assembly_symbols.json` | ADR-0006 R1/R2/R3：`runtime/` 生产代码不得出现 `meditation`/`reflection` 特性分支 |
| `guards` | `check_schema_allowlist.py` | `golden/runtime/schema_allowlist.json` | ADR-0006 R1 / ADR-0010：agent 配置只允许通用配置节（顶层 `compress_threshold` / `keep_recent_tasks` 收拢至 `compress` 插件 `with` 参数），特性专属节须经正式突破协议登记 |
| `guards` | `check_assembly_symbols.py` | `golden/runtime/assembly_symbols.json` | ADR-0006 R2 / ADR-0010：`assembly/` 不得新增 `resolve<Feature>`/`validate<Feature>`/`[Ww]ith*Resolver`/`*Port`/`*Resolver`、私有 `*Binder` 接口（除 `deliveryFlowBinder`）、`(With\|with\|Register\|register\|Mount\|mount\|Bind\|bind\|Wire\|wire)(Meditation\|Governance\|Telemetry\|Compress\|RL\|Delivery\|Approval\|Approver)*` 及私有模块/关闭器/排序/钩子后门（`shared*Module`/`*Module`/`record*Closer`/`ordered*Mount*`/`*Hook`） |
| `guards` | `check_durable_truth_registry.py` | `golden/runtime/durable_truth.json` | ADR-0006 R3 / ADR-0010：新增持久存储或持久键前缀必须登记在统一真相表中，守护 `Session(Source)` 单账本异步 `task` 与纯派生可丢弃快照，禁止私设旁路账本 |
| `guards` | `check_plugin_mounting.py` | `golden/runtime/plugin_mounts.json`、`architecture.json` | ADR-0006 R5 / ADR-0010：模块集合只允许在 `assembly/modules.go` 登记，内置模块仅经公开 `ModuleEnv{Facts, Waker, Committer, ContextWindow}` 与 `plugins:` 声明平权挂载 |
| `guards` | `check_dead_producers.py` | `golden/runtime/dead_producers.json` | 产品包中不存在无消费方的悬空生产函数（`*_test.go` 彻底不计入生产消费方，非导出符号仅由同包生产活根保活，导出符号须由其他目录非测试生产文件真实 import 目标包并按同包接收者消歧；仅公开外部宿主/SDK/契约入口允许显式豁免，过期豁免判红） |
| `guards` | `test_race_check.sh`、`test_verify_restart_prefix.py` | 内置正反样例 | 保证竞态门禁与重启前缀校验器自身不会把编译失败、空跑或截断误判为绿 |
| `contracts` | `check_runtime_architecture.py` | `golden/runtime/architecture.json` | 校验包 DAG 无环、无通配符豁免、所有一方产品包（含 `resources/prompts`，已移除 `api/document` 与 `features/rl/sample` 等旧重型包）均已登记且无越界 import 或陈旧 allow 边 |
| `contracts` | `codetools event-ownership --check` | `golden/runtime/architecture.json`（`event_ownership`） | 基于 `go/types` 对象身份核验通知身份、邮箱时点与消费记账的直接调用归属面 |
| `ci` | `test_ci_workflows.py` | `.github/workflows/ci.yml` | 防止旧工作流回流、必跑任务被加跳过条件、或 `ci-required` 聚合门失效 |

> ADR-0010 开放底座准入契约：内置与外部七方法 `api/durable.FactStore`（含 `ListScopes`、`SaveCheckpoint`、`LoadCheckpoint`）经 `GuardFactStore` 包裹，并以公开黑盒套件 `durabletest.VerifyFactStore` 作为适配器准入验真标准；派生检索 `memory/search.MemoryIndex` 统一经 `HydrateAuthorizedHits` 二次核验水合。

### ADR-0006 突破登记协议

若确需突破三挂点或新增持久真相面，须同时满足：

1. 新增 ADR 说明现有契约无法承载该需求；
2. 明确裁定依据；
3. 在对应 `golden/runtime/*.json` 注册表中登记条目并填写 `reason`、`adr`、`user_ruling` 与 `review_by`。任何过期或不再匹配代码的例外条目会被门禁直接判红并要求清除。

## 3. GitHub Actions CI（`.github/workflows/ci.yml`）

仓库仅保留**单一权威工作流** `.github/workflows/ci.yml`，在 `push`（`main`、`dev`）、`pull_request` 与 `workflow_dispatch` 上触发；同一 PR 的过时提交会自动取消（`cancel-in-progress: true`），主干推送与手动运行绝不被取消。所有必跑任务均不设 `paths` 跳过过滤、不设任务级 `if`、不设 `continue-on-error`。

| Job | 触发 | 职责 |
|---|---|---|
| `lint` | 每次 Push / PR | 执行 `bash scripts/lint.sh`、`go run ./scripts/codetools tracked-hygiene` 及 `scripts/scenarios/test_convert_trajectories.py` |
| `test-race` | 每次 Push / PR | 安装 `tmux`，运行 `bash scripts/gates/race_check.sh` 覆盖全部三个 Go 模块与 12 个集成测试包，并以 `GOMAXPROCS=1` 复跑 `tests/integration/execution` 与 `assembly` 调度地板见证 |
| `smoke-symptoms` | 每次 Push / PR | 安装 `tmux`，运行 `examples/wechat-bot` 下的 `-tags smoke` 用户体感症状锚（`^TestLocalSmokeSymptom`），显式拒绝任何 `--- SKIP` 或零匹配空绿 |
| `soak` | 仅手动 `workflow_dispatch`（`run_soak=true`） | 运行 `tests/integration/host` 的 `TestSoakContinuity`（30 轮写→压→召回→重启长跑） |
| `ci-required` | `if: always()`，依赖 `[lint, test-race, smoke-symptoms]` | 分支保护的唯一必需状态检查，校验全部三个上游必跑任务均为 `success` |

## 4. `golden/runtime/` 资产说明

| 文件 | 消费方 | 用途 |
|---|---|---|
| `architecture.json` | `check_runtime_architecture.py`、`check_plugin_mounting.py`、`codetools event-ownership` | 一方产品包白名单、包间依赖边 DAG、模块注册表定位与事件归属冻结表 |
| `schema_allowlist.json` | `check_schema_allowlist.py` | ADR-0006 R1 / ADR-0009 agent 配置通用节与受审例外表（当前为零例外） |
| `assembly_symbols.json` | `check_assembly_symbols.py`、`check_feature_boundary.py` | ADR-0006 R2 装配根特性路径符号登记（当前为零例外） |
| `durable_truth.json` | `check_durable_truth_registry.py` | ADR-0006 R3 持久存储与键前缀唯一真相登记表 |
| `plugin_mounts.json` | `check_plugin_mounting.py` | ADR-0006 R5 模块挂载受审例外表（当前为零例外） |
| `dead_producers.json` | `check_dead_producers.py` | 扫描包范围与外部接口回调豁免表 |
| `fold_plan_golden.json`、`fold_contract.json` | `memory/replay/age_segments_test.go#TestFoldPlanGolden` | 段龄折叠计划的逐字段金样与规则说明 |
| `scenarios.json` | `tests/integration/acceptance/scenario_contract.go` | 确定性契约验收场景合同（加载时以 Go AST 校验全部 `test_package:test_name` 与 `anchor_tests` 存在性） |
