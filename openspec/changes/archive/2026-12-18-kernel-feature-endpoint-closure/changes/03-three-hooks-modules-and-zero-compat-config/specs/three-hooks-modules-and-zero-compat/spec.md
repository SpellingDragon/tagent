# three-hooks-modules-and-zero-compat：03-three-hooks-modules-and-zero-compat-config

#### Scenario: governance hold 委托 approval 协同建单（无审批器时 fail-closed）与 api/plugin 模块可选诊断契约 [C5]
- 当 governance 风险规则配置 action: hold 并分别在挂载与未挂载 approval 模块的管线中拦截高危工具调用，且通过 Flow 读取各选装模块自报诊断读数
- 则 挂载 approval 时调用被挂起且审批账本真实生成对应待批请求（批准后可放行），未挂载 approval 时 fail-closed 转为 VerdictDeny 拒绝无单死锁，且 Flow 按注册模块聚合只读诊断快照

#### Scenario: meditation.Module 闭环启动 Reflection 链上可重放状态机，且 rl.Module 纯三挂点自包含采集 [C6]
- 当 经 meditation.Module.Build 挂载冥想模块注入外部事件触发反思并在未写新检查点时模拟崩溃重放日志，同时在零 Loop.SetCapture 专口下经 rl.Module 的 RequestHook/FactObserver/Close 采集主子回合轨迹
- 则 meditation 真实点火驱动反思注入并将放电与水位推进记入链上可重放事实使崩溃重放不重复反思同一批历史，rl 模块仅凭标准三挂点完整落盘并封口轨迹且自报模块诊断读数
