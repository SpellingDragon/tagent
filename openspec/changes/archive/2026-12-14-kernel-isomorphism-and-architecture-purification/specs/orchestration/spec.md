# orchestration Specification

## Purpose

定义 `kernel-isomorphism-and-architecture-purification` 多级变更的顶层编排契约：S5 首日直译红证先于生产改动落盘、反向依赖首波先行切断以激活全局禁止边围栏、包级无交集并发派发以及收尾双证据与概念棘轮净降准则。

## ADDED Requirements

### Requirement: 纯化变更首日直译红证先于生产实现落盘

编排者在修改任何非测试生产源码之前 SHALL 先将覆盖单向分层与薄组合根、单轨 Material 插件管线、亚线性查询与有界向量 LRU、主子同构回合引擎与 go.mod 对齐、以及目录 fsync 与存储底座纯化的首日必红测试锚落盘并采集真实失败日志，且 MUST 经承诺机判与独立只读子代理 S5 首轮语义审查放行并由人类签字锁定后方可进入生产实施。

#### Scenario: S5 生产零改动且红证完备

- **WHEN** 变更处于 S5 自审收口并呈交 LOGICAL_PLAN.html 待签字
- **THEN** 非 `_test.go` 的生产源码相对于基线 `586d3d67` SHALL 保持零改动
- **AND** `acceptance/red/C1.txt` 至 `C13.txt` SHALL 全部包含真实运行失败标记

### Requirement: 反向依赖首波切断与包级无交集并发调度

编排者 SHALL 在首波先行完成单向分层与状态所有权域的首个基础叶，切断全仓现存的两条跨层反向依赖边，使 `osmp done` 的全局禁止依赖边围栏自首波交单起即全程生效；后续波次仅当两个就绪叶的文件触碰集与 Go 包编译闭包互不冲突时方可并发分派。

#### Scenario: 首波净空反向边后四路无交集并发

- **WHEN** `01-unidirectional-layers-and-state-ownership#01.101` 尚未经 `osmp done` 落账
- **THEN** 调度器 SHALL NOT 提前派发依赖单向分层基线的后续波次工单；`01.101` 落账后，`02.201`、`03.301`、`04.401`、`05.501` 四张跨包无交集工单 SHALL 可同波并发推进

### Requirement: 概念棘轮净降与收尾双证据守恒

全变更进入 F 收尾态时，全仓门禁套件 SHALL 零错误退出，`golden/runtime/architecture.json` 的 `new_max` MUST NOT 超过既定概念预算上限且 `exported_interfaces_max` SHALL 由原上限实质下调至纯化后实测值以内，且 `acceptance/claims.tsv` 的全部承诺 MUST 同时具备首日红日志与非测试源码变异击杀凭据。

#### Scenario: 棘轮净降与变异击杀全绿

- **WHEN** 全部 13 个叶任务落账并运行 F1–F3 收尾校验与独立终审
- **THEN** `scripts/lint.sh`、`claims f` 与 `verify f` SHALL 全部以退出码 0 通过
