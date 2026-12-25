# OpenSpec 与定长拓扑折叠纪律（tagent）

根据 [ADR-0008](../docs/adr/0008-static-assembly-and-uniform-contracts.md) 与 [ADR-0010](../docs/adr/0010-minimal-open-kernel.md)，本仓库不维护 `openspec/specs/` 衍生规格副本，也不在 `openspec/changes/archive/` 中堆积历史归档目录。全仓架构、契约与行为真源固定为以下四项：

1. **架构裁决与总览**：`docs/adr/0001..0010.md` 与 [docs/ARCHITECTURE.md](../docs/ARCHITECTURE.md)
2. **定长拓扑基线**：`openspec/topology.json`（记录模块边界、公开端口、禁止依赖边、状态归属与核心门禁套件 `core_suite`）
3. **机械守卫注册表**：`golden/runtime/*.json` 与 `scripts/lint.sh`
4. **可执行行为验证**：各包单元/竞态测试、`tests/integration/...` 与宿主 `-tags smoke` 症状锚测试

## 目录职责

- `openspec/AGENTS.md`：本文件，定义变更管理与归档折叠规范。
- `openspec/topology.json`：全仓定长架构拓扑基线（Schema v3），每次多级规划变更收口时通过定长折叠就地更新，使仓库规划元数据体积恒定为 $O(1)$。
- `openspec/changes/<change-name>/`：仅在大型进行中变更执行期间临时存在；变更收口折叠后立即物理清空，不提交 0 字节占位文件（`scripts/codetools tracked-hygiene` 强制拒绝空文件入库）。

## 变更收口与归档流程

1. **全量门禁验真**：确认变更涉及的全部单测、三模块竞态检查与五阶段预检通过：
   ```bash
   bash scripts/preflight.sh
   ```
2. **定长折叠与文档同步**：
   - 使用 OSMP 多级规划引擎执行的变更，在 `synth` 验证通过后执行 `osmp fold` 将端口与状态演进折叠回 `openspec/topology.json`，自动清理临时 `openspec/changes/<change-name>/` 目录；
   - 手工局部补丁无需新建临时变更目录，若触及公开端口或架构说明，直接同步更新 `docs/ARCHITECTURE.md`、`docs/LINT_AND_CI.md` 或新增 ADR。
3. **追踪卫生复核**：提交前确认 `openspec/` 下仅保留受管非空文件（`openspec/AGENTS.md` 与 `openspec/topology.json`），不重新生成 `openspec/specs/` 或 `openspec/changes/archive/`，且 `go run ./scripts/codetools tracked-hygiene` 零告警通过。
