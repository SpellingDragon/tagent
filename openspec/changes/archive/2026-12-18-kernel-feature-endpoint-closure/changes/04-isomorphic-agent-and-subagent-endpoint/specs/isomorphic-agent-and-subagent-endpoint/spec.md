# isomorphic-agent-and-subagent-endpoint：04-isomorphic-agent-and-subagent-endpoint

#### Scenario: Loop 主/子同构 Flow 治理继承、全事实单次规范事件体 FactObserver、尾部动态 RoleSystem 与有界排空 [C7]
- 当 驱动主 Agent、声明式子 Agent 与动态子 Agent 执行回合与压缩事实观测，并在存在慢速回合与卡死底层流时调用有界停机排空
- 则 主/子 Agent 均按实例级 Flow 执行治理并对全部落盘事实以 DecodeEventBody 兼容的规范事件体精确触发一次 FactObserver（零 compress ErrEventBody 损失且 Loop.observed 有界），子 Agent 共享尾部动态 RoleSystem，且有界排空在预算内不提前腰斩、超时按预算返回不死等

#### Scenario: 物理剪除 tool/subagent 多轮 continuation 孤岛与独立 capture，恢复声明式子 Agent exec/mcp_* 完整工具面 [C8]
- 当 审计 tool/subagent 源码与符号面，并经 assembly 工具构建器装配显式声明了 exec、mcp_call、mcp_discover 与提示词文件的声明式子 Agent 及动态子 Agent
- 则 tool/subagent 包内不存在未接线的 continuationTable 或私自封口共享 sink 的 capture 包装器，Builder.Bind 不注入遮蔽治理的空 Flow，声明式子 Agent 完整获得 exec/mcp_call/mcp_discover 工具与非吞错提示词绑定，且委派协程受生命周期管控无悬挂写入
