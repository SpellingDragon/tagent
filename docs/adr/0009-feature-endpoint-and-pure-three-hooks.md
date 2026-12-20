# 特性终点收敛与纯三挂点闭合

**Status**: accepted（在 ADR-0006 三挂点与 ADR-0008 静态装配之上，完成五域特性终点收敛与全表零例外封口）

## Context

在 ADR-0008 完成静态装配与四大统一度量衡契约重构后，框架在走向长期稳定特性终点前仍残留五类结构性缺口：

1. **存储与检索边界缺口**：单层 `FactStore` 在已归档 `history.log` 尾部校验与 `ReadSlice` 切片读取上存在未闭环路径，`memory/search.StoreSearcher` 向量缓存的 `protected` 段在工作集漂移时可能僵死，深翻页与预算计算缺少上界防护。
2. **检查点与审批一致性缺口**：在线事实提交与 `CheckpointScope` 拍快照之间缺少原子互斥围栏，并发场景可能切出撕裂水位；冷启动恢复需读取历史业务正文；`ApprovalManager` 的事实与快照跨作用域落盘导致已拒审批重启复活。
3. **三挂点非对称特权与断路**：`features/rl` 依赖 `runtime/agent.Loop.SetCapture` 专口与 `assembly` 预扫描特权通道；`features/evolution/meditation` 未在 `Module.Build` 内闭环驱动反思状态机；`features/evolution/governance` 的 `hold` 裁决未与 `approval` 建单协同且依赖图中仍保留 `governance -> runtime/task/approval` 直接边；`assembly.DiagnosticReport` 硬编码特性专属字段。
4. **主/子 Agent 非同构与半截特性孤岛**：`tool/subagent` 残留未接线的多轮 `continuationTable` 与独立 `capture` 封口器，声明式子 Agent 装配遗漏 `exec`/`mcp_*` 工具面与尾部动态提示词路径，且存在 `tool/subagent -> features/rl` 反向边。
5. **旧配置兼容糖与守卫表例外残留**：`api/config` 与 `assembly/host_document.go` 残留 `meditation`/`governance`/`telemetry`/`storage` 专属配置节兼容糖，`golden/runtime/schema_allowlist.json` 仍背负 `meditation` 祖父债务，`golden/runtime/scenarios.json` 存在悬空测试锚点且验收加载器未做 AST 符号核验，`Run.Close` 停机排空尚未形成有界真排空闭环。

## Decision

五域一次封顶，不再做兼容层与版本后缀，将所有未计划特性健康交给三挂点的自由未来：

### 1. 单层 FactStore 校验封口与 StoreSearcher 双段 SLRU 抗僵死（D1 / ADR-01）

- `memory/ledger` 禁止对已归档 `history.log` 执行任何静默尾截断，收紧 `active.log` 半帧截断判据；`ReadSlice` 强制执行整帧 CRC32C 与 `PayloadSHA256` 校验，损坏必返回具名错误 `ErrArchiveCorrupt`；为冷休眠 `Scope` 驻留索引设界。
- `memory/search.StoreSearcher` 将向量缓存改为支持冷 `protected` 降级回 `probation` 的双段 SLRU，深翻页按请求窗口扩展双腿 TopK，并封堵 `memory/search` 与 `memory/replay` 中的整数溢出边界。

### 2. 检查点原子写围栏、帧头优先冷启动恢复与单作用域审批（D2 / ADR-02）

- `runtime/checkpoint.Consumer` 以统一提交-快照原子写围栏同步同一 `Scope` 内的 `FactStore.Append + ApplyFact` 与 `CheckpointScope` 的 `Scan(cut) + Snapshot`，保证 `CutSeq` 与全体 `StatefulConsumer` 状态严格原子一致。
- `RestoreScope` 第一阶段仅以 `HeadersOnly` 扫描帧头并按身份读取检查点帧，仅对 `Seq > minCutSeq` 的未快照尾部业务帧读取正文，休眠已快照会话实现零正文磁盘读取。
- `runtime/task/approval.ApprovalManager` 将带完整会话地址的审批请求、裁决事实与快照统一归位至 `durable.Session(addr)`，杜绝重启后已拒审批复活；禁止 `features/evolution/governance` 直接依赖 `runtime/task/approval`，前置 `governance` 命中 `hold` 时在 `CallPayload.Meta` 写入待审协议交由后序 `approval` 统一建单并返回带 `ref` 的 `VerdictHold`（未挂载 `approval` 时 fail-closed 转为 `VerdictDeny`）。

### 3. 纯三挂点自包含模块与可选模块自报诊断（D3 / ADR-03）

- 在 `api/plugin` 确立轻量可选模块诊断与运行时宿主回调端口；所有可选模块完全通过 `PreHook[T]` / `PostHook[T]`、`StatefulConsumer`、`Diagnostics` 与 `Bundle.Close` 自包含运作。
- `features/evolution/meditation.Module.Build` 经 `ModuleEnv` 端口闭环实例化并驱动 `Reflection` 状态机，将放电与水位推进落为链上可重放事实，保证崩溃恢复幂等。
- 物理移除 `runtime/agent.Capture` 接口、`Loop.SetCapture` 专口及 `assembly` 预扫描 `openTrajectoryCapture`，`features/rl.Module` 完全通过 `RequestHook`、`FactObserver` 与 `Bundle.Close` 自包含采集轨迹并自报诊断。
- 移除 `assembly.DiagnosticReport` 中硬编码的 `Reflection`/`Training`/`Telemetry` 专属字段与组合根具体插件指针强转，泛化为通用只读模块读数表 `Modules map[string]any`。

### 4. 纯粹单轮全同构子 Agent 与受控生命周期（D4 / ADR-04）

- 物理删除未接线的 `tool/subagent/continuation.go` 与 `tool/subagent/capture.go`，在 `golden/runtime/architecture.json` 中将 `tool/subagent -> features/rl` 移入 `forbidden` 并清除残留 `Builder.Capture` 描述。子 Agent 定型为纯粹单轮同构委派，多轮长会话编排交由外部插件自由演进。
- 恢复声明式子 Agent 对 `exec`、`mcp_call`、`mcp_discover` 工具面与尾部动态 `RoleSystem` 提示词的同构装配；动态与声明式子 Agent 统一继承实例级 `Flow` 治理，所有已落盘事实以规范事件体精确触发一次 `FactObserver`，并保持 `Loop.observed` 有界窗口与受控后台委派生命周期。

### 5. 零兼容静态配置、全表零例外守卫与有界真排空（D5 / ADR-05）

- 物理移除 `api/config.MeditationSpec`/`TelemetrySpec` 及 `assembly/host_document.go` 中 `meditation`/`governance`/`telemetry`/`storage` 专属配置节兼容糖，任何已退场旧节在创建任何工作目录前即返回 `config.ErrUnknownConfigKey`。
- `golden/runtime/schema_allowlist.json` 清零 `meditation` 祖父债务，四大守卫表（`architecture.json`、`schema_allowlist.json`、`assembly_symbols.json`、`plugin_mounts.json`）与 `durable_truth.json` 实现全表零例外、零陈旧条目；`golden/runtime/scenarios.json` 全部锚点 100% 真实在场，并由 `tests/integration/acceptance.LoadScenarioContract` 通过 Go AST 符号存在性校验阻断空绿。
- `examples/wechat-bot/tagent.yaml` 与 `tagent.rl.yaml` 全部迁移至纯 `plugins:` 标准声明，测试内联配置归位 `agents.<id>.memory`，`examples/cli-host` 与 `examples/wechat-bot` 均严格运行于零兼容静态内核。
- `Run.Close` / `Host.Close` 按 `CloseRequest` 预算有界排空常驻循环、投递重试与受控子任务，接通 `SetDeliveryPending` 与同步任务通知回流，停机时落盘 `Framework` 与全受触碰会话检查点，超期未收束的阻塞写入者记入 `DrainReport.Unsettled` 有界返回。

## Consequences

- **正面**：核心包实现彻底的零特权三挂点闭环与主/子执行核 100% 同构；持久化、检查点、审批与停机排空全部收敛为可机检不变量；四大守卫表归零例外且验收合同带 AST 真源校验，阻断文档或测试漂移导致的空绿。
- **代价**：不提供旧配置节（`meditation`/`governance`/`telemetry`/`storage`）向后兼容，调用方须一次性迁移至标准 `plugins:` 与 `agents.<id>.memory`；内核不内置多轮子 Agent 续接状态机或专用录制通道。
- **边界**：ADR-0001..0008 原样保留；未来若确需新增非三挂点突破，仍须严格遵守 ADR-0006 突破登记协议（ADR + 明确裁定 + 带审期注册表条目）。

## Amendments（atomic-config-and-dataflow-closure）

以下演进项取代上文初版实现细节（历史原文保留以供溯源）：

1. **单一原子化全可选 `api/config` 与真接线校验**：物理删除 `api/document`；`api/config` 统一承接 `builtin:<name>` 内建嵌入模板（`resources/prompts`）、裸宿主工具名与 `{ agent: <id>, ... }` 委派简写、`MergePluginMounts` 消减（含顶层 `-compress` 禁用继承）与正数 `context_window` 自动启用零参数 `compress`、加载期单一 `baseDir` 锚定、缺失提示词或 `skill_dirs` 拒启动（`skill_dirs` 自动纳入只读 `ReadRoots`），并在 `assembly` 真接线 `memory.engine.embedding -> memory/embedder.New`（缺密钥或跨 Agent 冲突拒启动）；物理删除 `read_root`、`max_tool_iterations` 与未接线幽灵参数 `telemetry.endpoint`。
2. **受围栏单一提交口、全局单向锁序、轮转断电自愈与频率素描 SLRU**：确立 `checkpoint.scopeFence -> 业务 mu` 全局单向锁序（短锁预占位/锁外 `CommitFact`/失败回滚，消除跨 goroutine AB-BA 死锁）；`checkpointRecord` `EventID` 引入单调快照世代序号根除 ABA 吞帧，运行期达门槛自动快照并调用 `RotateToHistory`（借轻量 `rotate.intent` 实现半帧断电 $O(1)$ 截断自愈，冷启动按需惰性加载 `history.log`）；`StoreSearcher` 升级为 4-bit Count-Min Sketch 频率素描准入突破 `>= 2*maxEntries + 1` 候选死线。
3. **`{Allow < Hold < Deny}` 全序格、单次核销审批与对称治理预算**：以顺序无关的全序格取代 `CallPayload.Meta` 私有待审协议；宿主经 `Host.Approvals()` 暴露唯一会话级审批账本（批准单消费即落盘 `ApprovalConsumed` 单次核销，拒绝与逾期单受 TTL 过期释放，`fuse` 按唯一 `batch.id` 与每 Agent `SetAgentFuseLimits` 建单）；`governance` 改为 `PreCall` 只读查额配合 `Apply` 事件折叠对称扣减预算；`examples/wechat-bot` 移除 `app.wechat.approval_*` 双轨键与写锁冲突双进程 `approve` CLI，收敛至守护进程在线实时通知与白名单审批；`Run.Diagnostics(ctx, filter)` 收敛为双参签名。
4. **`ModelObserver`、`rl` 世代子目录隔离、免 `send` 冥想受权投递与独立 `cleanupCtx` 停机**：新增 `ModelObserver` 供 `rl`（排他锁下 `gen-NNNNNN/` 运行世代子目录隔离与 `sampledModel.EffectiveGenerationConfig` 采样透传）与 `telemetry` 单通道观测；`meditation` 经 `WithPortsResolver` 按精确 `AgentID` 受权消费，免 `send` 工具将非空结论受权投递至 `deliver_to` 活跃业务会话（排除 `reflection` 自身）并在成功消费后推进 `discharge` 水位；`scopedConsumer` 严格按 `AgentID` 隔离状态，主/子单 `RoleSystem` 同构且动态按名调用已声明 Agent 不被父配置遮蔽；`borrowedToolSet` 经 `ServerRegistry.Borrow` 引用计数保护共享 MCP 借用；`Run.Close` 先停后台写者与排空子任务，再以独立有界 `cleanupCtx` 零吞错落盘 `Framework` 与全脏 `Scope` 检查点及模块封口。

