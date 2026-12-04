# 03 门禁、规格与文档（gates-and-specs）

父变更依赖 checkpoint-driven-retention：[../../proposal.md](../../proposal.md)

## 边界与依赖

- 依赖：01.101/01.102/01.103（删除符号与 golden 键）、01.104（builtin 8 个；事件变异 P0 已改指、P8 已删除）、02.201（节奏常量与恢复边界）、02.202（完整地址/同代快照规格）、02.203（归档行为）、03.301（清理后的登记表）。
- 被依赖：F1–F4。
- 接口：`check_window_bounds.py` 增加冻结 allowlist、形态门与反事实字段；删除 `check_dod_coverage`、`dod_predicates.json`、CI `archive-preflight` 及其在 lint/runtime workflow/runtime plan/事件变异中的消费者；事件变异 P1–P7 改指仍存在的生产测试或门（P0 与 P8 已由 01.104 落定，本域核对 P8 零残留）；主 spec 只接收具名 delta，一级 orchestration 只保留编排契约。
- 禁止：不改产品代码；不改冻结归档；不把历史审报告重新变成当前派发依据。

## Why

原门只查“有没有登记”，六个旋钮因此漏网。用户要求删过程门、保留正确性门，并把窗口登记表改成默认拒绝新增的冻结门。

## What

- 03.301 冻结 allowlist + 顶层数值字段形态门 + 反事实字段。
- 03.302 删 DoD 覆盖门、归档前流程门及全部下游消费者；适配 schema 与事件变异 P1–P7 的 evidence_ref（P0 目录计数改 8 与 P8 删除已由 01.104 完成），P4 改指 framework/session 恢复边界；spec hygiene 基线与主 spec 清理由 03.303 在转正后处理。
- 03.303 主 spec delta、勘误、wiki/GLOSSARY/OPERATION/CHANGELOG/README/godoc；一级 orchestration 只留编排、依赖、合并与放行；OPERATION 与回退文档记录旧 framework 切面遇多 agent session 拒 boot 的处置。

## Scope

触碰集见 [../../ORCHESTRATION.md](../../ORCHESTRATION.md)。基线快照在 [../../acceptance/baseline/](../../acceptance/baseline/)。
