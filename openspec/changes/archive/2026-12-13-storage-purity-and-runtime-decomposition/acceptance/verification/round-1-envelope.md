# 审核包络 r1（S5 阶段规划与首日红证独立审查，派发前冻结）

- changed: 新建多级变更 `openspec/changes/storage-purity-and-runtime-decomposition`（顶层四件套与 ORCHESTRATION.md、6 个二级域四件套与 closure.tsv/derived.tsv、acceptance/claims.tsv 与 C1–C10 首日红日志）及 6 个首日必红锚测试文件（非测试生产源码零改动）
- invariants:
  - a 非测试生产源码在 S5 阶段相对于基线 fd31b1fe 保持零改动
  - b 存储范围隔离、历史中间损坏零截断、范围打开零读历史与流式定点读、冷启动按框架切点字节水位惰性打开休眠会话热日志四项直译锚均走真实公共入口且首日死于目标症状
  - c 插件单一 Material 契约收口与全仓 10 个生产插件 Port 退役闭环无遗漏且不抬升概念棘轮
  - d 请求前部仅保留历史会话投影与当轮已落定轨迹，系统提示词、可见技能正文、可用插件清单、未结任务状态与 InjectEnvironment 统一常驻尾部 DynamicSystem，且 environment_block 开关零兼容下线并覆盖 scenarios.json S13
  - e vectorLeg 派生向量缓存以存活事件引用与文本摘要为唯一权威，不建持久化第二真相、不引入未登记窗口常量且严守分区授权
  - f assembly 三大子系统下沉至 runtime/compress、runtime/delivery、runtime/checkpoint 与 memory/replay 后，不新增未绑定导出命名类型（new<=59、interfaces<=85）且每新建产品文件<=500行，覆盖 architecture.json、durable_truth.json、window_bounds.json 同步
- exclusions: 尚未执行的 S6 生产代码实现与 F 阶段变异补丁文件（S5 阶段 mutation 列按契约置 -）
- probe-budget: 最多 12 次只读命令或文件读取（直接批量检查 git status、规划工件与首日红锚测试源码，禁止逐文件碎片化漫游，禁止修改仓库任何文件）
- stop: 包络 a–f 逐条有实证凭据，真实语义缺陷入 frontier，包络外观察入 observations，无阻断缺陷则 frontier 填 空 且 verdict 填 放行
