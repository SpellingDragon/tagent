# orchestration Specification

## Purpose

定义 `storage-purity-and-runtime-decomposition` 多级变更的顶层编排契约：启动门首日红证、域间解锁与并发隔离、概念与架构门禁守恒以及收尾双证据放行准则。

## ADDED Requirements

### Requirement: 首日直译红证先于生产实现落盘

编排者在修改任何非测试生产源码之前 SHALL 先将覆盖存储隔离与惰性启动、单一插件材料契约、尾部动态上下文注入、派生向量缓存及组合根解耦的首日必红测试锚落盘并采集真实失败日志，且 MUST 经承诺机判与独立语义审查放行后方可进入生产实施阶段。

#### Scenario: S5 生产零改动且红证可机判

- **WHEN** 变更处于 S5 自审收口并准备进入 S6
- **THEN** 非 `_test.go` 的生产源码相对于基线 `fd31b1fe` SHALL 保持零改动
- **AND** `acceptance/claims.tsv` 中的全部承诺锚 SHALL 真实运行失败并在 `acceptance/red/` 留有含 `FAIL` 标记的原始输出

### Requirement: 并发派发受传递闭包与单写白名单约束

编排者 SHALL 依据波次调度脚本计算的就绪集派发叶任务；仅当两个就绪叶的文件触碰集与包编译测试闭包互不冲突时方可并发执行，任何叶任务完成 MUST 经生命周期脚本在验证命令成功退出后登记入台账。

#### Scenario: 跨域共享组合根串行解锁

- **WHEN** `05-assembly-subsystem-extraction` 尚未满足 `01-scoped-storage-and-lazy-boot` 与 `03-tail-dynamic-context` 全部叶完成前置
- **THEN** 调度器 SHALL NOT 解锁 `05` 域下任何子系统搬迁叶，防止语义修改与文件迁移同场冲突

### Requirement: 架构棘轮与收尾双证据守恒

全变更实施完成进入收尾阶段时，全仓门禁套件 SHALL 成功退出，架构策略登记的新增概念上限与导出接口上限 MUST NOT 上调，且承诺登记表每条记录 MUST 同时具备首日红日志与非测试代码变异击杀凭据。

#### Scenario: 收尾门禁与变异击杀全绿

- **WHEN** 全部六个二级子域叶任务完成并进入 F2 与 F3 验收
- **THEN** `validate.sh review`、`validate.sh witness`、`validate.sh comments`、`validate.sh closure`、`validate.sh claims f`、`validate.sh verify f` 与 `bash scripts/lint.sh` SHALL 全部退出 0
