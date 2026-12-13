# ORCHESTRATION: storage-purity-and-runtime-decomposition

## 一、结论

消除基线 fd31b1fe 遗留的五组设计承诺与实际运行背离根因：按 durable.Scope 纯化存储读写并守护损坏历史日志零截断与冷启动惰性打开热 WAL、单轨收口 api/plugin.Material、将系统提示词与可用插件清单及未结任务执行情况和 EnvironmentInject 统一迁入请求尾部常驻动态上下文并下线 environment_block 开关、为混合检索 vectorLeg 补齐纯内存派生向量缓存、以及将压缩折叠与交付账本与检查点恢复三大子系统从 assembly/ 下沉且不抬升概念预算棘轮；全流程经签字快照锁与无状态喂食器驱动：W1(01-scoped-storage-and-lazy-boot#01.101, 02-plugin-material-convergence#02.201, 04-derived-vector-recall#04.401)；W2(01-scoped-storage-and-lazy-boot#01.102, 02-plugin-material-convergence#02.202, 04-derived-vector-recall#04.402)；W3(01-scoped-storage-and-lazy-boot#01.103, 03-tail-dynamic-context#03.301)；W4(03-tail-dynamic-context#03.302)；W5(03-tail-dynamic-context#03.303)；W6(05-assembly-subsystem-extraction#05.501)；W7(05-assembly-subsystem-extraction#05.502)；W8(05-assembly-subsystem-extraction#05.503)；W9(06-coherence-and-contract-sync#06.601)；W10(06-coherence-and-contract-sync#06.602)。

## 二、编排四问

- **次序**：W1(01-scoped-storage-and-lazy-boot#01.101, 02-plugin-material-convergence#02.201, 04-derived-vector-recall#04.401)；W2(01-scoped-storage-and-lazy-boot#01.102, 02-plugin-material-convergence#02.202, 04-derived-vector-recall#04.402)；W3(01-scoped-storage-and-lazy-boot#01.103, 03-tail-dynamic-context#03.301)；W4(03-tail-dynamic-context#03.302)；W5(03-tail-dynamic-context#03.303)；W6(05-assembly-subsystem-extraction#05.501)；W7(05-assembly-subsystem-extraction#05.502)；W8(05-assembly-subsystem-extraction#05.503)；W9(06-coherence-and-contract-sync#06.601)；W10(06-coherence-and-contract-sync#06.602)，按前置满足与 `touches` 连通分量合单并发派发。
- **授权**：每单严格限制于叶 `touches` 白名单，禁止触犯 `forbidden_edges`。
- **凭据**：一律经 `osmp done` / `leaf done` 凭运行器事件写入 `acceptance/ledger.tsv`。
- **释放**：任一工单落账后运行 `osmp step` 纯函数重算就绪集当场续派。

## 三、明细

详见 [design.md](design.md)（D1–D5）与 `LOGICAL_PLAN.html` 四视图。

## 四、台账

- `r1`（S1–S2）：用户确认全量纳入 A + B1 + B2 + C1、零兼容纯化存储层、追加冷启动惰性打开热 WAL、全套机判并直推 S6；随后针对请求装配提出设计纠偏并确认并入 B3（历史前缀居前 + 系统提示词/可用插件/任务状态/`InjectEnvironment` 统一常驻尾部注入，移除 `environment_block` 开关，顶层保留原生 `Request.Tools`）。已创建顶层变更 `storage-purity-and-runtime-decomposition`。
- `r2`（S5 放行 → 进入 S6）：顶层与六域 `validate.sh review`、`closure`、`claims s5`（C1–C10 十条首日红证落档，非测试生产代码零改动）、`constants`、`wave` 与独立语义审查 `round-1`（`validate.sh verify s5` 绿，`frontier: 空`，`verdict: 放行`）全部通过；已吸收 `round-1` 四项观察 O1–O4（`examples/contract/api_plugin/*.go` 全量迁 `Material`、冷启动采用 `(journalBytes, historyBytes)` 二元字节水位防切换同长碰撞、`Search` 入口即时 `Reference` 存活剔除、尾部动态段预算核对）。现按 `DISPATCH` 启动 S6 Wave 1。
- `r3`（S6 Wave 1–4 实施收口与 `round-2` 独立验证）：按波次与传递闭包完成六子域全部 15 个叶任务（`01.101`–`06.602` 全部由 `validate.sh leaf done` 实证登记入 `acceptance/ledger.tsv`，`leaf status` 六域全满，`wave` 无就绪叶）；F 阶段独立验证 `round-2`（`acceptance/verification/round-2.md`）确认 O1–O4 闭环、行数与概念预算及 10 项静态门禁全绿，检出 1 项阻断回归入 `frontier`（`./memory/ledger` 全包测试中 `TestSessionNavigationResidentIsBounded` 因多分区事件归档入 `history.log` 后 `matchesSessionEventPartition` 仅看活跃热 WAL 而漏读历史分区）。
- `r4`（`round-2` frontier 根因修复）：在 `memory/ledger/{journal_kv,session_journal,segment_store,kv_original_store}.go` 维护会话范围 `store:seat` 单调 `seatPartitions` 真相并在存在归档记录时保留历史分区可见性，同时在已知完整 `OriginalRef.Owner` 时按确定性排序经 `durable.Session(owner)` 定点读取事件体，刷新 `acceptance/mutations/C2.patch`；复跑 `go test -race ./memory/ledger -count=1` 全包与 `validate.sh claims f` 全绿。
- `r5`（F 阶段 `round-3` 终审放行与 F1–F4 收尾就绪）：独立只读验证子代理完成 `round-3`（`acceptance/verification/round-3.md`，绑定 `round-3-envelope.md` `sha256=7d00faeb8262c7525143be7846470dc0650bac9b4ca1b1dfb42ac1576dfbaa4a`），`frontier: 空`、`verdict: 放行`，`validate.sh verify f` 通过；复跑 `bash scripts/lint.sh`（`lint: ok`）、`validate.sh review`、顶层与六域 `validate.sh closure`、`validate.sh claims f`（`C1`–`C10` 全部绿灯且 10 份生产变异补丁全部击杀）、`validate.sh constants` 全部 `exit 0`；在隔离临时树完成 8 份二级域 delta spec 与一级 `orchestration` delta spec 的 `openspec archive` 转正预检（`openspec validate --all --strict` 163/163 全绿，`check_spec_hygiene.py` 0 违规，转正净增 +0 篇 / +95 行）。已勾选 `F1`–`F4`，现停于法定停点待用户明示授权提交与归档。
- `r6`（升级对齐 `openspec-multilevel-planning-8b6edcb4`）：按新版技能规范将未提交预归档变更迁回活跃路径 `openspec/changes/storage-purity-and-runtime-decomposition`，建立唯一结构化计划真源 `plan.json`（完整承载 6 域 15 叶、8 份二级 OpenSpec delta 规格、2 项派生结构与 10 项承诺见证）并渲染 `LOGICAL_PLAN.html` 四视图，补齐 12 列 `acceptance/claims.tsv`（`witness`）、全写面 `acceptance/comment-scope.txt` 与 `acceptance/constraint-comments.tsv`，进入 `osmp` 签字锁定与独立终审哈希绑定流程。
