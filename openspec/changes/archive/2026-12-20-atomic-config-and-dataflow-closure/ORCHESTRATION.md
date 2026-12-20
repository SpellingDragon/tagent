# ORCHESTRATION: atomic-config-and-dataflow-closure

## 一、结论

针对 main@8588185c 全仓对抗审计揭露的 15 项生产断路与全配置面拉网新揪出的 3 项线上断路（共 18 项缺陷与 9 项二义/幽灵配置冗余），以五域十叶一次彻底封口：第一，在 runtime/checkpoint 建立统一受围栏事实提交通道（原子完成 FactStore.Append 填回真实 Seq/PayloadSHA256、checkpoint.ApplyFact 水位与脏集推进及锁外单次 FactObserver 通知），为检查点帧引入单调世代盐根除 ABA 幂等吞帧复活，按确定性门槛接通 FactStore.RotateToHistory 热盘归档并回卷异步 StartFiler，补齐 HeadersOnly 帧尾 CRC32C 与 ReadSlice(limit=0) 校验及独立切片拷贝，并将 StoreSearcher 的 seenOrder Ghost 窗口扩至 >=2x maxEntries 根除 >maxEntries 锁步自踩踏；第二，彻底重梳原子化全可选配置面（不写即不用或回退 //go:embed 内建固定模板备用，写了按配置文件目录 baseDir 单次规范化为绝对路径且缺失必报错），消除双套 YAML 方言、幽灵字段（Refs/ParentID/TaskPolicy/Endpoint/MaxToolIterations/read_root）、api/document 单使用方中转包、Run.promptDir 二次拼接及 skill_dirs 错拼 prompt_dir，将 read_file 唯一收归支持 BaseDir+ReadRoots 的 tool/file 多根沙箱；第三，纯化 api/plugin 移除单模块 6 端口、10-bit PartitionID、ModuleEnv.Meta 与 4 个 MetaHold 前缀 私有常量，将 ComposePre 确立为 {Allow < Hold < Deny} 三值全序格折叠（100% 顺序无关），由执行核 Loop 经单一受围栏 ApprovalBook（Host.Approvals() 公开、durable.Session(addr) 隔离）统一结算单工具审批与批量风暴熔断并消除 governance 风险后门与双写审计；第四，补齐 rl 与 telemetry 双模块共享的 ModelObserver 回合观察契约与带 DecisionID/工具 Schema/采样配置的 RequestPayload，闭环 meditation 精确 AgentID 命名空间受权单通道消费、deliver_to 活跃会话投递、reflection 外部投递过滤与放电前幂等水位，修复 rl AttemptRecord/按 DecisionID 对齐/默认持久快照与排他目录锁、telemetry 嵌套 message 解码及 4 模块双通道重复折叠，并在 assembly 实现 mergePluginMounts 单次 BuildAll（context_window>0 自动激活 compress）、主/子采样与共享 MCP noCloseToolSet 借用全同构及先排空子任务后拍全脏 Scope 停机快照；第五，加固 check_dead_producers.py（单目录包边界、非导出函数禁 _test.go 自证与异包同名误救、导出符号跨包 import 限定与同包多接收者消歧）与 check_runtime_architecture.py（拦截非根子包陈旧 allow 边），更新白名单与指纹，将 examples/wechat-bot 与 cli-host 彻底迁移至原子化新配置并打通全部首日直译症状总锚由红转绿。；全流程经签字快照锁与无状态喂食器驱动：W1(02-atomic-config-and-builtin-templates#02.201, 02-atomic-config-and-builtin-templates#02.202)；W2(01-fenced-commit-ledger-and-slru#01.101)；W3(01-fenced-commit-ledger-and-slru#01.102)；W4(03-verdict-lattice-and-scoped-approval#03.301)；W5(03-verdict-lattice-and-scoped-approval#03.302)；W6(04-three-hooks-modules-and-isomorphic-assembly#04.401)；W7(04-three-hooks-modules-and-isomorphic-assembly#04.402)；W8(05-gates-hosts-and-symptom-closure#05.501)；W9(05-gates-hosts-and-symptom-closure#05.502)；W10(06-concurrency-durability-and-e2e-closure#06.601, 06-concurrency-durability-and-e2e-closure#06.602, 06-concurrency-durability-and-e2e-closure#06.603)；W11(06-concurrency-durability-and-e2e-closure#06.604)。

## 二、编排四问

- **次序**：W1(02-atomic-config-and-builtin-templates#02.201, 02-atomic-config-and-builtin-templates#02.202)；W2(01-fenced-commit-ledger-and-slru#01.101)；W3(01-fenced-commit-ledger-and-slru#01.102)；W4(03-verdict-lattice-and-scoped-approval#03.301)；W5(03-verdict-lattice-and-scoped-approval#03.302)；W6(04-three-hooks-modules-and-isomorphic-assembly#04.401)；W7(04-three-hooks-modules-and-isomorphic-assembly#04.402)；W8(05-gates-hosts-and-symptom-closure#05.501)；W9(05-gates-hosts-and-symptom-closure#05.502)；W10(06-concurrency-durability-and-e2e-closure#06.601, 06-concurrency-durability-and-e2e-closure#06.602, 06-concurrency-durability-and-e2e-closure#06.603)；W11(06-concurrency-durability-and-e2e-closure#06.604)，按前置满足与 `touches` 连通分量合单并发派发。
- **授权**：每单严格限制于叶 `touches` 白名单，禁止触犯 `forbidden_edges`。
- **凭据**：一律经 `osmp done` / `leaf done` 凭运行器事件写入 `acceptance/ledger.tsv`。
- **释放**：任一工单落账后运行 `osmp step` 纯函数重算就绪集当场续派。

## 三、明细

详见 [design.md](design.md)（D1–D5）与 `LOGICAL_PLAN.html` 四视图。

## 四、台账

- 编译初始化：从唯一计划真源 `atomic-config-and-dataflow-closure` 单向生成物理 OpenSpec 产物。
- 波后独立只读偏差审计裁决（W5–W7 补差重开）：W5(`03.302`) 检出取消回合 `ModelObserver` 上下文隔离、`ApprovalManager` 回退 `AppendCommitted`、正锚恢复/取消覆盖及 5 处级联死函数；W6(`04.401`) 检出跨重启 `seal.json` 顶层累计 `Records` 与未封口残余拒开、流取消清理、跨包同名锚函数 `closure` 唯一性及伴生零调用 `Observe`/`ModelObserver` 清理；W7(`04.402`) 检出 `meditationFacts` 精确 `AgentID` 过滤、`description_file` 锚定 `promptBase`、`final_round.prompt_file` 决议、`-approval`/`-delivery` 按 Agent 门控及 `(subagentCloser).Close` 死方法。在进入 W9(`05.502`) 收紧死生产者与架构门禁前，按 §三 补差重开 `03.302 -> 04.401 -> 04.402` 依次经官方 `osmp done` 彻底清零并刷新写面围栏快照。
- 波后独立只读偏差审计裁决（W8 补差重开）：W8(`05.501`) 检出微信宿主工具 `Hold` 挂起单微信通知触发衔接、`loadWechatConfig` 相对路径按配置文件目录锚定且 `EnsureDirs()` 后移至 `assembly.Boot` 之后、白名单内 6 处陈旧文档/模板注释同步及 `tagent.rl.yaml` 原样异地 CWD 与 `bench-bridge WithApprover` 回归单测，排在 `04.402` 补差完成后依次落账再进入 W9(`05.502`)。
