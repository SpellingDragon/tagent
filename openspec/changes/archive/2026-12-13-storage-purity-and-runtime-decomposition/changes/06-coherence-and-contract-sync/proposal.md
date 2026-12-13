# Proposal: 06-coherence-and-contract-sync

## Why

M6: 全域契约快照、权威文档同步与公共宿主端到端联合验收：刷新 Godoc API 快照与公开产品面基线、同步 EXTENSIONS/OPERATION/wiki 权威文档，并在公共宿主 Boot 入口完成五大问题域联合回归与全仓门禁验收

## What Changes

- `06.601`：运行 gen_godoc.sh 刷新 docs/api/，同步 docs/EXTENSIONS.md、docs/OPERATION.md 与 wiki 并核验公开契约面与已退役兼容面
- `06.602`：完成五大问题域在公共 Boot 宿主入口上的端到端联合回归并跑通全仓门禁套件零错误

## 边界与依赖

- 依赖：04-derived-vector-recall、05-assembly-subsystem-extraction
- 被依赖方：无
- 接口面：assembly.Boot
- 禁止：禁止公开反射面残留已退役 Port 或 EnvironmentBlock、禁止文档增长突破 doc_budget 棘轮
