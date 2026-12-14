# 审核包络 r2（S5 阶段 round-1 退回项闭环与全量规划独立复审，派发前冻结）

- changed: 修补 `openspec/changes/kernel-isomorphism-and-architecture-purification/plan.json`（闭环 round-1 frontier F1/F2/F3 与 observation 3：补齐 `02.201`、`02.202`、`04.402`、`05.501` 跨文件调用方与同包测试写面并精准对齐 `StorageFile`/`RustViking*` 退役符号表述）、单向重编译派生四件套与离线签字四视图 `LOGICAL_PLAN.html`、同步刷新 `acceptance/comment-scope.txt` 与 `acceptance/constraint-comments.tsv`（保持非测试生产源码相对基线 586d3d67 零改动，13 个首日必红锚测试与 `acceptance/red/C1.txt` 至 `C13.txt` 完整在档）
- invariants:
  - a 非测试生产源码在 S5 阶段相对基线 586d3d67 保持零改动，全部门禁（review/witness/comments/closure/claims s5/check_concept_budget/check_runtime_architecture）机判全绿
  - b round-1 frontier F1 彻底闭环：`04.402` 的 `touches` 已完整覆盖 `tool/subagent` 同包伴生文件（`handoff.go`、`handoff_test.go`、`capture.go`、`capture_test.go`、`target.go`、`assemble.go`、`assemble_test.go`）、`assembly/run.go`、`examples/contract/tool_subagent/Delegation_example.go` 及全部外部子回合测试调用方（含 `projection_assembly_test.go`、`scenario_s12_test.go`、`subagent_call_test.go`、`subagent_handoff_test.go`、`delegation_face_binding_test.go`），且 W7 独占波次无并发冲突
  - c round-1 frontier F2 彻底闭环：`05.501` 的 `touches` 已纳入 `memory/ledger/segment_store_test.go` 与 `tests/integration/history/storage_capabilities_test.go`（后继 `03.302` 与 `05.502` 均显式依赖 `05.501`，串行零冲突），且 `goal` 精确对齐 `StorageFile`/`RustVikingBinary`/`RustVikingConfig`/`ErrRustVikingMissing` 实际退役符号
  - d round-1 frontier F3 与文档写面彻底闭环：`02.201` 的 `touches` 已纳入 `tests/integration/evolution/reflection_scope_watermark_test.go` 同步清理 `ObservationSource` 编译期断言，`02.202` 已纳入 `examples/wechat-bot/README.md`，跨波次 W2 至 W5 无编译断裂
  - e 13 个首日必红锚测试（C1 至 C13）均走真实生产入口、首日编译通过并死于目标症状，且 C13 顶层签字锁定锚零编译期依赖待删或未建符号，确保 S6 原封不动可转绿
- exclusions: 尚未执行的 S6 生产代码实现、主 specs 转正（F4 执行）及 F 阶段变异补丁文件 `acceptance/mutations/C1.patch` 至 `C13.patch`
- probe-budget: 最多 10 次只读命令或文件读取（核验 git status/diff、round-1.md 全部 frontier 闭环情况、plan.json 写面与波次 DAG、派生四件套一致性及全部 S5 门禁，严禁修改任何已存在文件，仅将逐字复审报告写入 `acceptance/verification/round-2.md`）
- stop: 包络 a–e 逐条附实证凭据，round-1 F1–F3 逐一核实关闭，无任何残留或新引入阻断缺陷则 frontier 填 空 且 verdict 填 放行
