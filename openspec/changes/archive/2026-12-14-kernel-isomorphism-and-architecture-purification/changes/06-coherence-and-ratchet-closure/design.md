# Design: 06-coherence-and-ratchet-closure

06.601 收紧 architecture.json（exported_interfaces_max 下调至 <=78）、product_surface_baseline.json 与 check_concept_budget.py 并同步 docs/api、EXTENSIONS、OPERATION、GLOSSARY、wiki 及 doc_budget.json；06.602 在公共 Boot 入口运行五大症状联合回归与全量门禁。

- `06.601` 触碰集：`assembly/ratchet_surface_anchor_test.go`, `docs/EXTENSIONS.md`, `docs/GLOSSARY.md`, `docs/OPERATION.md`, `docs/api`, `docs/notes/trpc-fork-patch-assessment.md`, `docs/wiki/agent/agent-architecture.md`, `docs/wiki/memory/memory-architecture.md`, `docs/wiki/platform/agent-behavior-matrix.md`, `docs/wiki/platform/org-hot-reload.md`, `docs/wiki/platform/platform-subsystems.md`, `docs/wiki/platform/resource-ownership.md`, `docs/wiki/plugin/plugin-architecture.md`, `docs/wiki/tool/tool-architecture.md`, `golden/runtime/architecture.json`, `golden/runtime/scenarios.json`, `golden/runtime/spec_hygiene.json`, `scripts/gates/check_concept_budget.py`, `scripts/gates/doc_budget.json`, `scripts/gates/product_surface_baseline.json`, `scripts/gates/test_check_runtime_architecture.py`
- `06.602` 触碰集：`assembly/purification_coherence_anchor_test.go`
