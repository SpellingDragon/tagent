# three-hooks-modules-and-isomorphic-assembly：04-three-hooks-modules-and-isomorphic-assembly

#### Scenario: 闭环 meditation 精确命名空间受权投递与放电幂等、rl DecisionID 对齐 AttemptRecord 与排他锁持久快照、telemetry 嵌套消息解码及单通道折叠 [C7]
- 当 挂载 meditation（配 deliver_to 与默认内建模板）触发反思并模拟停机中断重开、默认配置多实例挂载 rl 经历首轮请求取消与次轮工具调用后封口退出、以及挂载 telemetry/compress/delivery 消费在线事实
- 则 meditation 严格校验 AgentID 读授权、向活跃目标会话真实投递反思摘要且重启不重复跑已放电水位；rl 按 DecisionID 精确产出含原生响应/ToolCalls/Usage 的 AttemptRecord 且退出后快照正文可读、seal.json 校验通过（并发同目录互斥拒绝）；telemetry.LogObserver 正确输出嵌套 role/content/calls 且四模块均无双通道重复折叠

#### Scenario: 加载期单一 baseDir 路径规范化、单次 BuildAll（context_window 自动激活 compress）、Host.Approvals()、主/子全同构、MCP 借用隔离与先排空后全脏 Scope 停机快照 [C8]
- 当 在异地 CWD 以相对 prompt_dir/skill_dirs/file.read_roots、顶层 approval + Agent 级 governance/-approval、context_window>0、主/子采样参数及动态子 Agent 共享 MCP 启动 Boot，并在后台子任务与恢复态脏会话存在时调用 Close
- 则 加载期一次性规范化路径零双拼零裸奔（物理移除 api/document 与 DiagnosticSwitches），context_window 自动激活 compress，Host.Approvals() 可直接裁决分层 hold，主/子采样与 declared.Flow 全同构且单轮子 Agent 不关全局 MCP，Close 先排空子任务（超期入 Unsettled）再对全部脏/恢复态 Scope 拍停机快照
