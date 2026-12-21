# OpenSpec 变更与归档纪律（tagent）

自 [ADR-0008](../docs/adr/0008-static-assembly-and-uniform-contracts.md) 起，本仓库不再维护 `openspec/specs/` 长期主规格副本；自 [ADR-0010](../docs/adr/0010-minimal-open-kernel.md) 起，本仓库亦不保留冗余衍生规格与历史归档债。架构与行为真源统一为：

- 架构裁决：`docs/adr/0001..0010.md` 与 `docs/ARCHITECTURE.md`
- 机械守卫与契约注册表：`golden/runtime/*.json` 与 `scripts/lint.sh`
- 行为测试：各包单测与 `tests/integration/...`

`openspec/changes/` 仅用于组织正在进行中的大型变更提案、计划与验收证据，并通过 `openspec/changes/.gitkeep` 保持目录骨架受控（在清空历史归档或完成变更收口后不丢失目录）。完成后经 ADR、守卫与测试落地即可收口清理，不在 `openspec/changes/archive/` 中堆积冗余衍生规格副本或历史归档债。

## 收口与归档流程

1. 确认变更全部验收门禁、三模块 `bash scripts/lint.sh` 与 `bash scripts/gates/race_check.sh` 均已通过，且架构裁决已同步至 `docs/adr/` 与 `docs/ARCHITECTURE.md`。
2. 如需调用 OpenSpec 归档命令，须跳过主规格同步并避免重新生成已废止的 `openspec/specs/` 目录：
   ```bash
   openspec archive <change-name> --skip-specs -y
   ```
   收口完成后清理不再需要的衍生归档目录，仅保留 `openspec/changes/.gitkeep` 与进行中变更。
3. 归档或清理后运行 `bash scripts/preflight.sh` 确认全量门禁与追踪卫生均保持绿色。
