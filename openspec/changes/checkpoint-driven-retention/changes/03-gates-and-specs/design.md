# 03 设计：门禁、规格与文档

## 门禁删留

| 门 | 处置 | 理由 |
|---|---|---|
| `check_plugin_mounting.py` | 保留 | 三挂点动态拓展不变量 |
| `check_dead_producers.py` | 保留 | 无死代码/无未接线脚手架 |
| race 聚合与分片 | 保留 | 并发正确性 |
| 严格解码 | 保留 | 未知键/重复键/尾随文档拒绝 |
| `check_window_bounds.py` | 重写 | 冻结 allowlist + 形态门 + 反事实 |
| `check_dod_coverage.py` + `test_check_dod_coverage.py` + `dod_predicates.json` | 删除 | 过程记账门，不抓产品正确性 |
| CI `archive-preflight` + `archive-preflight.sh` | 删除 | 归档流程门；F1–F4 已承担归档前核对 |

## 删除消费者清单

删除生产者时必须同步处理以下消费者，不能只删文件：

- `scripts/gates/lint.sh`：删 DoD 自测、DoD evidence 检查和 archive-preflight 调用，保留仍存在的门。
- `scripts/gates/test_check_runtime_workflow.py`：删对 `archive-preflight` job、`needs`、`if: always()` 与 evidence bundle 的期待，改为断言该流程门不存在且保留门仍接线。
- `scripts/gates/test_check_runtime_plan.py`：删 DoD 步骤替身、缺证据必红等过程契约，保留产品步骤与仍存在门的检查。
- `scripts/gates/check_runtime_plan.py`：删已废 DoD/归档前概念与步骤。
- `scripts/gates/check_event_integrity_mutations.py`：P0–P7 的 `evidence_ref` 不得再引用 `dod_predicates.json` 或 `check_dod_coverage.py`（P0 已由 01.104 改指，P1–P7 归本域）；P8 已由 01.104 随摘要预算删除，本域只核对其零残留。

## 事件变异处置

| 变异 | 处置 |
|---|---|
| P0 concrete-mount | 保留；`expect_assertion` 与目录计数改 8，evidence_ref 改指 `assembly/plugin_catalog_test.go#TestBuiltinCatalogMountsEveryFeature` 与 `check_plugin_mounting.py` |
| P1 identity-overwrite | 保留；evidence_ref 只指 `memory/ledger/segment_store_test.go#TestFactCommitAnswersNewExistingConflictUncertain` |
| P2 reducer-bypass | 保留；evidence_ref 只指 `assembly/checkpoint_test.go#TestSeedFactReusesTheReducer` |
| P3 slice-bypass | 保留；evidence_ref 只指 `runtime/state/durable_test.go#TestDurableLoadReadsTheTaskSlice` |
| P4 window-unbounded | 保留并按新恢复机理改写；mutation 与 assertion 只针对 framework cut 的全局上界，不能把 session cut 当全局 cut；evidence_ref 指向 `TestFrameworkCheckpointDoesNotUseSessionCut`、`TestTwoSessionsRecoverAcrossSessionCheckpoint` |
| EVID-04 position-boundary | 保留；01.102 删除 `RequestBoundary.ProjectionBudget` 后由 01.104 重写 `assembly/request.go` 的 patch 锚，击杀语义仍是“边界按身份而非位置” |
| P7 midband-summary-feed | 保留；evidence_ref 只指 `tests/integration/history/symptom_anchor_midband_test.go#TestSymptomAnchorMidbandProcessRecalledByTicket` |
| P5 legacy-clause | 保留；evidence_ref 只指 `check_spec_hygiene.py` 及其自测 |
| P6 dead-producer | 保留；evidence_ref 只指 `check_dead_producers.py` 及其自测 |
| P8 fixed-budget | 已由 01.104 删除（其 patch 锚 `plan.SummaryBudgetBytes`/`DefaultAgeSummaryTextLimit` 随 01.101 退场）；本域只核对 `MUT-DOD-P8-fixed-budget` 零残留 |

P0–P7 的击杀由 CI 的事件变异 `--all --json --out` 或 03.302 落档的真实变异运行证据承担；登记表自测 `test_check_event_integrity_mutations.py` 只证明登记自洽（已启用变异的锚与断言在场、计数正确），不证明击杀。

## 冻结门

1. `window_bounds.json` 键集只减不增；新增条目须 `raises` + `independent_need` + `counterfactual`。
2. `AgentSpec` 与 storage tier **顶层**新增数值字段未登记即红；嵌套段既有数值旋钮不在本门范围。
3. 决定 checkpoint 时机、封段或搬迁的常量/键未登记即红；`guarded_files` 固定为 `assembly/checkpoint.go`、`memory/ledger/journal_kv.go`、`memory/ledger/archive.go`，扫描其中未登记的 `int`/`time.Duration` 常量，协议与格式常量按 JSON 冻结基线登记。
4. 基线存于 JSON，不依赖 CI 的“上一提交”。

## 规格处置

- MODIFIED：`config-hot-reload`、`plugin-mounting`、`task-skeleton-compression`、`compression-pipeline`、`code-documentation`、`storm-fuse`（REMOVED+MODIFIED）、`session-checkpoint-material`（MODIFIED+ADDED）。
- REMOVED+ADDED：`request-budget-accounting`、`hot-log-bounds`、`log-archival`（REMOVED+MODIFIED+ADDED）。
- REMOVED：`orchestration`「预算门唯一来源（乙）的编排守护」「预算归位 rename 与注册表同原子单」。
- 一级 `orchestration` 重写为只含编排、依赖、合并与放行；产品 Requirement 只在域 spec。
- MODIFIED/REMOVED：`orchestration`「c75 症状直译锚启动门」以 MODIFIED 或 REMOVED delta 清理正文细节，不再只附勘误；`orchestration`「预算门唯一来源（乙）的编排守护」正文在归档前先清理到 hygiene 通过，F4 仍删除整条。
- MODIFIED：`config-hot-reload`「死字段清除与指纹归位」、`compression-pipeline`「压缩的判定与执行各成事实」、`task-skeleton-compression`「老带段整段折叠为一条历史综述」；整块替换含 Scenario。
- 勘误：`orchestration`「契约守护」、`code-documentation`「godoc 与消费者文档预算键归位」、`storm-fuse` Purpose 句。历史 body 不改写。

## 锚

- α⁺：`test_registered_items_pass`、各保留门 exit 0。
- α⁻：`test_new_registration_without_raises_is_red`、`test_registration_without_counterfactual_is_red`、`test_unregistered_numeric_budget_field_is_red`、`test_cadence_constant_is_red`、已删概念与其消费者残留 grep。
- αᶜ：CI lint job 实际调用 `check_window_bounds` 与保留门；`gen_godoc.sh --check` 证明文档与源码一致；事件变异 P0–P7 仍被击杀、P8 已退场（击杀由 CI 的 `--all --json --out` 或 03.302 的真实变异证据承担，登记表自测不证明击杀）。
