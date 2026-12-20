# concurrency-durability-and-e2e-closure：06-concurrency-durability-and-e2e-closure

#### Scenario: scopeFence 外置单一锁序消除 AB-BA 死锁与无锁读 map、RotateToHistory 借 rotate.intent 半帧断电 O(1) 自愈与冷启动零历史双读、以及 StoreSearcher 频率素描突破 >=2x maxEntries+1 准入 [C11]
- 当 跨多 goroutine 并发执行 MemoryRegistry.Register/Advance/Complete 与 MemoryStore.Consume 同时高频执行 CheckpointScope/RestoreScope、在 RotateToHistory 追加 history.log 写出半帧且未替换 active.log 时断电重启（以及无 rotate.intent 时注入 history.log 尾损坏）、对归档后会话执行冷启动 RestoreScope，并向 StoreSearcher（maxEntries=64）连续多轮输入 >= 200 条（>2x maxEntries+1）固定顺序未缓存候选且并发执行 Search
- 则 全程 -race 零死锁与零并发 map panic（预占位在 CommitFact 失败时精确回滚），有 rotate.intent 的半帧 history.log 自动 O(1) 截断自愈而无 intent 的损坏仍严格报 durable.ErrArchiveCorrupt，冷启动零读取 history.log 正文且同 fileStamp 不做二次全盘重验，StoreSearcher 在第 2 轮稳定完成候选准入且并发 Search 不互踢刚入 probation 条目

#### Scenario: ApprovalManager 批准单次核销上链与拒绝 TTL 过期、fuse 按唯一 batch.id 建单与每 Agent CallCap 覆盖 Delta、governance 事件折叠对称扣预算及流式 Delta 聚合 [C12]
- 当 同一会话某 (tool, args) 获批执行一次后再次发起相同调用、某被拒请求越过 TTL 后重申、多轮风暴熔断生成相同调用集但不同 DecisionID、governance 中 action=hold 获批执行或非 hold 规则被后序钩子拦截、以及模型以多帧 IsPartial Delta 流式返回正文/思考链/ToolCalls
- 则 首次批准重入执行即原子落盘核销使第二次相同调用必须重新挂起待审，过期拒绝不再永久封死会话，fuse 按唯一 batch.id 独立建单且每 Agent CallCap 覆盖 Message/Delta ToolCalls，governance 仅对实际放行落盘调用对称扣减预算，流式响应完整聚合全部增量帧且 openspec 工具不将 dyld 崩溃误报为计划不存在

#### Scenario: meditation 免 send 工具受权正文投递与成功后置放电水位、rl.Module 运行世代子目录隔离跨崩溃/重启零覆写与 sampledModel 采样透传、以及 telemetry 裁除幽灵 endpoint [C13]
- 当 在无 send 宿主工具环境下触发配了 deliver_to 的 meditation（含首轮模型报错失败与次轮产出非空反思结论）、在 rl.Module 经历未写 seal.json 的非优雅崩溃后重启及优雅重启后同会话二次采样（带 sampledModel 采样声明）、以及向 telemetry 传入已裁除的 endpoint 参数或观测工具执行日志
- 则 meditation 首轮失败保留窗口能量不丢事件、次轮将非空结论真实送达 deliver_to 活跃业务会话（排除 reflection 自身）后再落盘 discharge 水位；rl.Module 在排他锁下开辟新世代子目录 gen-NNNNNN 成功启动且不覆写前代已封存快照（底层单代 NewFileCaptureWriter 仍拒未封存残余），sampledModel 真实透传生效 Sampling；telemetry 对 endpoint 具名报 unknown key 且 LogObserver 输出非空工具名

#### Scenario: assembly 真接线 Memory.Engine.Embedding、主/子单 RoleSystem 与已声明目标继承、scopedConsumer AgentID 隔离、skill_dirs 校验与只读并入、MCP Borrow 引用计数、已取消 ctx 下独立 cleanupCtx 零吞错停机及 wechat-bot 在线实时审批闭环 [C14]
- 当 Boot 加载声明了 memory.engine.embedding（含缺密钥与正常注入）、skill_dirs、顶层 -compress、多 Agent 共享插件与主/子 system_prompt.text 或动态 call_subagent(name=declared) 的配置，在外部信号 ctx 已取消或存在未收束子任务(!drained)下执行 Host.Close，并在 wechat-bot 触发单工具/批量熔断待审通知与在线批准
- 则 Memory.Engine 真实装配向量引擎且缺 api_key_env 或缺失 skill_dirs 立即拒启动，read_file 可读 skill_dirs 且不静默放开部署根可写，主/子请求均只含唯一 RoleSystem 且已声明子 Agent 不被父配置遮蔽，scopedConsumer 零跨 Agent 串音，顶层 -compress 生效，WithApprovals 受围栏恢复，Host.Close 在已取消 ctx 下仍成功落盘最终检查点与 rl seal.json 且 !drained 不吞 I/O 错误，wechat-bot 挂起即实时推送通知且移除双进程写锁冲突 CLI
