# Proposal: kernel-feature-endpoint-closure

## Why

以五域一次封顶完成 tagent 框架的特性终点收敛：第一，封闭单层 FactStore 在 history.log 与 ReadSlice 上的损坏校验缺口，修复 StoreSearcher 向量缓存 protected 段永久锁死与分页预算整数溢出；第二，为 runtime/checkpoint 建立在线提交与快照切口的原子写围栏并实现先帧头后尾部正文的两阶段冷启动按需恢复，同时将 ApprovalManager 持久化事实与快照统一归位至单作用域以根除已拒审批重启逆转复活；第三，打通 governance hold 委托 approval 统一建单、meditation 模块链上可重放反思状态机与 rl 模块纯三挂点自包含轨迹采集，并在 api/plugin 确立模块可选自报诊断契约；第四，物理剪除 tool/subagent 未接线的多轮 continuation 孤岛与独立 capture 封口器，恢复声明式子 Agent 的 exec/mcp_call/mcp_discover 完整工具面，打通动态与声明式子 Agent 的 Flow 治理继承、全事实单次 FactObserver 规范事件体观测、尾部动态 RoleSystem 提示词组装及受控协程生命周期；第五，物理清零 api/config 与 assembly 全部旧特性专属配置节兼容糖（meditation/governance/telemetry/storage）及 schema_allowlist 例外、剥离 Loop.SetCapture 内核录制专口与 assembly 特性具象强转、将 DiagnosticReport 特性字段泛化为通用模块读数表、兑现 Run.Close 有界真排空并将 examples/wechat-bot 双 YAML 迁移至标准 plugins 声明，把一切未计划特性健康交给三挂点的自由未来。

### 用户原话症状

- **S1**：「让我们继续往下走，走出一条干净的路，走向框架的特性终点——健康的让没有计划的特性交给一个自由的未来；物理删除未接线的 continuationTable（subagent 定型为纯粹单轮全同构委派），剥离 assembly/Loop 的 rl 特权预扫描与专用 CaptureFace，收敛至纯三挂点」
- **S2**：「我们的核心应该是小而精美的，有所接受，遇上问题时保持充分的开放性；不做兼容，有不合理的或者过时的机制就清理；五域一次封顶，甚至没有版本后缀」
- **S3**：「在 meditation.Module 内闭环启动 Reflection 并将放电与水位推进落为链上可重放事实；将 Diagnostics 特性专属字段泛化为通用模块读数表」
- **S4**：「删除全部专属配置节语法糖（meditation/governance/telemetry/storage）并清零 schema_allowlist 例外（迁移 wechat-bot YAML 至 plugins:）；approval 归位单作用域；governance hold 交 approval 统一建单」

### 必答一问

- 问：若全部 10 个叶任务与收尾门禁全绿完成，框架是否仍残留未接通的半截特性孤岛（subagent 多轮 continuationTable、rl 内核录制专口与特权预扫描）或旧特性专属配置节兼容糖（meditation/governance/telemetry/storage 与 schema_allowlist 例外）、子 Agent 委派是否仍静默剥离 exec/mcp_call/mcp_discover 工具或漏跑 FactObserver、并发提交与快照是否仍会撕裂切口或使已拒审批重启逆转复活、governance hold 是否仍会无单死锁、meditation 是否仍断路不启动反思、以及 Host.Close 是否仍会提前腰斩在途请求或死锁挂起？
- 答：不会——未接线的 continuationTable 与 rl 内核录制专口已物理剪除，subagent 定型为纯粹单轮全同构委派（exec/mcp_call/mcp_discover、尾部动态 RoleSystem、Flow 治理与 FactObserver 全对齐）；FactStore 归档零静默截断、ReadSlice 强制帧级校验且 StoreSearcher 缓存具备 protected 降级淘汰；checkpoint 提交与快照具备原子写围栏且冷启动按需先读帧头后读尾部正文；approval 事实与快照统一归位单作用域且与 governance hold 协同建单；meditation 模块闭环驱动 Reflection 并将放电与水位推进落为链上可重放事实；Diagnostics 泛化为通用模块读数表且旧配置兼容糖与 schema_allowlist 例外全部清零；Run.Close 按排空预算有界排空全部常驻循环与受控子任务。

## What Changes

- **01-factstore-and-search-purity**（M1: 单层 FactStore 损坏校验封口与 StoreSearcher 双段 SLRU 抗僵死收口）：封闭 memory/ledger 在 history.log 静默尾截断、active.log 中部帧长越界截断与 ReadSlice 裸读无校验上的持久契约缺口并为冷休眠 Scope 索引设界；修复 memory/search 向量缓存 protected 段永久僵死、深翻页单腿硬截断及分页/重放预算整数溢出
- **02-checkpoint-fence-and-approval-scope**（M2: 检查点提交-快照原子写围栏、冷启动帧头优先恢复与审批单作用域闭合）：闭合 runtime/checkpoint 在线事实提交折叠与快照切口的原子互斥围栏并实现先 HeadersOnly 读帧头、仅按需读尾部未快照业务正文的两阶段冷启动恢复；将 runtime/task/approval 持久化事实与检查点快照统一对齐至单作用域并支持前置治理待审标记幂等建单
- **03-three-hooks-modules-and-zero-compat-config**（M3: 三挂点模块真闭环（governance hold 协同、meditation 可重放点火、rl 纯三挂点采集与模块自报诊断））：在 api/plugin 增设轻量可选模块诊断与运行时宿主回调端口；打通 governance action: hold 与 approval 的协同建单（无审批器时 fail-closed）；在 meditation.Module 内闭环驱动 Reflection 循环并将放电/水位推进落为链上可重放事实；使 rl.Module 完全经三挂点自包含采集轨迹并自报诊断
- **04-isomorphic-agent-and-subagent-endpoint**（M4: 主/子 Agent 100% 同构执行核与未接线 subagent 多轮续接孤岛物理剪除）：修复 runtime/agent.Loop 在动态/声明式子 Agent 上的 Flow 治理继承、全事实单次规范事件体 FactObserver 观测、尾部动态 RoleSystem 组装、Loop.observed 有界窗口与有界停机排空；物理剪除 tool/subagent 中未接线的多轮 continuation 续接表与独立 capture 封口孤岛，并修复 assembly 工具装配对声明式子 Agent exec/mcp_* 工具的静默剥离与提示词吞错
- **05-zero-compat-assembly-and-host-closure**（M5: 零兼容配置去糖、零特判静态组合根、有界真排空 Close 与双宿主/守卫封顶）：清零 api/config 与 assembly 旧特性专属配置节兼容糖、Loop.SetCapture 内核录制专口、组合根具体插件指针强转及 DiagnosticReport 特性专属槽位；收口 Run.Close 真排空、同步任务通知回流、SetDeliveryPending 接线与全活跃作用域检查点；将 golden/runtime 守卫表例外全部清零并迁移 examples/wechat-bot 双 YAML 与架构文档至终态
