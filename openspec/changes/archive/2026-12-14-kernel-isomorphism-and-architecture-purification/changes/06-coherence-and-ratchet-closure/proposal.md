# Proposal: 06-coherence-and-ratchet-closure

## Why

M6: 概念与产品面棘轮净降、权威文档同步及五大纯化域端到端闭环：实质下调导出接口概念棘轮上限与测试钩子基线、刷新 Godoc 快照与权威文档，并在公共 assembly.Boot 入口完成五大纯化域联合回归及全仓门禁验收

## What Changes

- `06.601`：将 golden/runtime/architecture.json 的 exported_interfaces_max 下调至 <=78、清理 product_surface_baseline.json 与 check_concept_budget.py 已退役条目、重生成 docs/api 快照并同步 EXTENSIONS/OPERATION/GLOSSARY/wiki 与 doc_budget.json
- `06.602`：在公共 assembly.Boot 入口完成五大纯化域端到端联合回归与全仓 lint.sh 门禁闭环验收，锁死薄组合根单向依赖、单轨 Material、亚线性查询与有界向量 LRU、主子同构内核及目录 fsync 持久底座

## 边界与依赖

- 依赖：01-unidirectional-layers-and-state-ownership、02-single-track-material-pipeline、03-sublinear-query-and-bounded-search、04-subagent-kernel-isomorphism、05-honest-durable-storage
- 被依赖方：无
- 接口面：assembly.Boot / scripts/lint.sh
- 禁止：禁止上调 new_max 或 exported_interfaces_max、禁止保留 stale 豁免行、禁止在权威文档残留已删除旁路接口或旧包路径
