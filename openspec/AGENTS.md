# OpenSpec 变更与归档纪律（tagent）

自 [ADR-0008](../docs/adr/0008-static-assembly-and-uniform-contracts.md) 起，本仓库不再维护 `openspec/specs/` 长期主规格副本，架构与行为真源统一为：

- 架构裁决：`docs/adr/0001..0008.md` 与 `docs/ARCHITECTURE.md`
- 机械守卫与契约注册表：`golden/runtime/*.json` 与 `scripts/lint.sh`
- 行为测试：各包单测与 `tests/integration/...`

`openspec/changes/` 仅用于组织正在进行中的大型变更提案、计划与验收证据；变更完成后归档至 `openspec/changes/archive/YYYY-MM-DD-<change-name>/`。

## 归档流程

1. 确认变更全部验收门禁、三模块 `bash scripts/lint.sh` 与 `bash scripts/gates/race_check.sh` 均已通过。
2. 执行无主规格同步归档（避免重新生成已废止的 `openspec/specs/` 目录）：
   ```bash
   openspec archive <change-name> --skip-specs -y
   ```
3. 归档后运行 `bash scripts/preflight.sh` 确认全量门禁与追踪卫生均保持绿色。
