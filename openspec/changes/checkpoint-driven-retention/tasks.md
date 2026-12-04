# Tasks：checkpoint-driven-retention（一级只编排）

> 本文件只编排。派发唯一依据是 [ORCHESTRATION.md](ORCHESTRATION.md) 与各子变更 `tasks.md`。
> 启动门：02.200 在 `ab894c51` 上重跑 T1/T3 症状锚红，先证明折叠判定/产物自动产生会话 checkpoint，红日志入 `changes/02-checkpoint-retention/acceptance/red`，01.101 方可派发。
> 波次只是汇报分组；解锁以依赖叶有同候选通过证据为准。

```mermaid
flowchart TD
    S["02.200 症状锚 T1/T3 重红"]:::crit --> A["01.101 配置面删键与默认派生"]
    A --> A2["01.102 删除请求预算门"]
    A --> A4["01.104 binding 变更即时刷新存量会话窗口"]
    A2 --> A4
    A4 --> A3["01.103 删除长上下文熔断机制与 FuseLimits 字段"]
    A3 --> B2["02.202 完整地址折叠链与判定时快照"]
    A4 --> B1["02.201 删节奏、run 级折叠触发并分离恢复所有权"]
    A3 --> B1
    B2 --> B1
    B1 --> B3["02.203 cut 无条件化、维护完成与归档候选"]
    B1 --> B4["02.204 存量根与热窗端到端锚"]
    B3 --> B4
    B1 --> G1["03.301 allowlist 冻结门"]
    A --> G1
    A2 --> G1
    A3 --> G1
    G1 --> G2["03.302 删过程门、全部消费者与 golden 适配"]
    A --> G2
    A2 --> G2
    A3 --> G2
    B3 --> G2
    A4 --> G2
    B1 --> G2
    B2 --> G3["03.303 规格与文档同步"]
    B1 --> G3
    B3 --> G3
    A2 --> G3
    A3 --> G3
    A4 --> G3
    G2 --> G3
    G1 --> F["F1–F4"]:::crit
    G3 --> F
    classDef crit fill:#fdd,stroke:#c00;
```

## 子变更清单（二级，含孙任务级前置）

| 子变更 | 域 | 孙任务 | 前置 | 波次 |
|---|---|---|---|---|
| [02-checkpoint-retention](changes/02-checkpoint-retention/tasks.md) | checkpoint 与热窗 | 02.200 T1/T3 症状锚重红 | 无 | W0 |
| [01-config-surface](changes/01-config-surface/tasks.md) | 配置、折叠与绑定 | 01.101 删五个键、默认归档、`context_window` 必声明 | 02.200 重红 | W1 |
| [01-config-surface](changes/01-config-surface/tasks.md) | 配置、折叠与绑定 | 01.102 删除请求预算门 | 01.101 | W2 |
| [01-config-surface](changes/01-config-surface/tasks.md) | 配置、折叠与绑定 | 01.104 binding 事件即时刷新存量窗口 | 01.101、01.102（αᶜ 依赖预算门删除）；排在 01.103 之前 | W2 |
| [01-config-surface](changes/01-config-surface/tasks.md) | 配置、折叠与绑定 | 01.103 删除长上下文熔断机制与 `FuseLimits` 字段 | 01.102；次序在 01.104 之后 | W2 |
| [02-checkpoint-retention](changes/02-checkpoint-retention/tasks.md) | checkpoint 与热窗 | 02.202 完整地址折叠链（含 notice 读面）与判定时快照 | 01.101、01.103（01.104 传递） | W2 |
| [02-checkpoint-retention](changes/02-checkpoint-retention/tasks.md) | checkpoint 与热窗 | 02.201 删节奏、run 级折叠触发并分离恢复所有权 | 01.102、01.103、01.104、02.202 | W2 |
| [02-checkpoint-retention](changes/02-checkpoint-retention/tasks.md) | checkpoint 与热窗 | 02.203 cut 无条件化 + 维护完成 + 归档候选 + 八个探针测试 | 01.101、02.201 | W3 |
| [02-checkpoint-retention](changes/02-checkpoint-retention/tasks.md) | checkpoint 与热窗 | 02.204 T1/T3 转绿 + T5 存量根锚 | 02.203、02.201、01.102 | W3 |
| [03-gates-and-specs](changes/03-gates-and-specs/tasks.md) | 门禁、规格与文档 | 03.301 allowlist 冻结门 | 01.101、01.102、01.103、02.201 | W4 |
| [03-gates-and-specs](changes/03-gates-and-specs/tasks.md) | 门禁、规格与文档 | 03.302 删过程门、全部消费者与 golden 适配 | 01.101、01.102、01.103、01.104、02.201、02.203；验证前置 03.301 | W4 |
| [03-gates-and-specs](changes/03-gates-and-specs/tasks.md) | 门禁、规格与文档 | 03.303 主 spec delta + 文档同步 | 01.102、01.103、01.104、02.201、02.202、02.203、03.302 | W4 |

## 收尾 F 任务（一级直管）

- [x] F1 契约变更面一致断言：代码 diff 以 `ab894c51` 为基线；四主规格与 `doc_budget.json` 以 [acceptance/baseline/](acceptance/baseline/) 为基线，两组分别对账 design D4/D6，前置转正不得计成本次漂移 —— 验证：`openspec validate checkpoint-driven-retention --strict --no-interactive` exit 0，且 diff 清单逐条入 run notes
- [x] F2 全量门禁：`go build ./...`、`go vet ./...`、`go test ./... -short -count=1`、`go test -race`（受影响包，10 次）、`bash scripts/gates/lint.sh` 与 `python3 scripts/gates/check_doc_budget.py`（两者均在 ORCH 定义的 `doc-budget 候选检出` 执行，`spec_hygiene` 同树）、`python3 scripts/gates/check_window_bounds.py`、`bash scripts/gates/check-openspec.sh`、`bash scripts/gates/gen_godoc.sh --check` —— 验证：各命令独立 exit 0
- [x] F3 DoD 与症状锚：T1–T9 红绿两次证据；五键两常量零残留；S5 独立审可迭代，历史轮次（各已完成轮次，含 round-6 及更晚）阻断与报告原样保留，当前状态见 ORCHESTRATION 台账；仅末轮 frontier 空且 verdict 放行 —— 验证：`bash <skill>/scripts/validate.sh claims openspec/changes/checkpoint-driven-retention f` 与 `verify … f` exit 0
- [ ] F4 归档 + 导览（需用户明示）：`openspec archive checkpoint-driven-retention`（不 `--skip-specs`、不 `--no-validate`）；核对 03.303 的域级转正与 `doc_budget.json` 的 baseline/raises；验证：归档后 `bash scripts/gates/check-openspec.sh`、`python3 scripts/gates/check_doc_budget.py`（在 ORCH 定义的 `doc-budget 候选检出` 上执行）与 `python3 scripts/gates/check_spec_hygiene.py` exit 0；本轮不提交、不推送
