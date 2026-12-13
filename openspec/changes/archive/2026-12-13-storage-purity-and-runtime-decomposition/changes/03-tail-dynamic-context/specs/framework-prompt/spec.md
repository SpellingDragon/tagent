## MODIFIED Requirements

### Requirement: 环境块作为动态能力清单追加在请求末尾

每次模型请求装配 SHALL 采用单一常驻布局：请求消息前部 MUST 仅按时间序承载历史会话投影与当轮已落定对话轨迹（及终轮收尾提示），系统提示词、当前可见声明与后加载技能正文、插件环境注入趟产出的环境块、以及包含可用工具与技能与外部服务清单和提示词版本与未结任务执行情况的运行环境节 SHALL 合并为最后一条系统角色消息追加在请求末尾 [C6] [C7] [C8]。配置声明面 MUST NOT 保留控制尾部环境段开关的布尔字段，严格配置解码遇到该已退役字段名时 MUST 具名拒绝 [C6]。模型适配器的系统消息前置重排 SHALL 保持关闭，使系统提示词热更新、技能可见面窄化或未结任务状态演进均不改变前部历史消息前缀字节 [C7]；原生工具声明 SHALL 继续通过请求顶层工具字段按稳定顺序传递；插件环境注入趟任一实例返回错误时 MUST 拒绝当次请求装配 [C8]。

#### Scenario: 严格解码具名拒绝已下线的环境块开关字段

- **WHEN** 使用 `DecodeStrict` 加载包含 `environment_block` 键的配置文档或检查 `config.AgentSpec` 结构体字段
- **THEN** `AgentSpec` 不含 `EnvironmentBlock` 字段，且 `DecodeStrict` 返回指明未知字段 `environment_block` 的错误（`TestAgentSpecOmitsEnvironmentBlockSwitch`、`TestStrictDecodeRejectsRemovedEnvironmentBlockField`）

#### Scenario: 提示词与技能热变更不扰动前部历史会话前缀

- **WHEN** 会话连续执行多轮请求，中途热修改系统提示词文件并动态变更可见技能与工具集合
- **THEN** 请求前部的历史会话投影消息字节保持恒定不变，系统提示词、可见技能正文与可用插件清单统一出现在末尾最后一条 `RoleSystem` 消息中（`TestRequestPrefixHoldsHistoryOnlyWhileTailCarriesPromptAndSkills`、`TestPromptAndSkillHotChangePreservesHistoryPrefixBytes`）

#### Scenario: 尾部动态段携带未结任务执行情况与插件环境注入且失败闭锁

- **WHEN** 运行中存在未结异步任务且挂载了 `EnvironmentInject` 插件（分别验证正常产出块与返回错误两种情形）
- **THEN** 正常情形下末尾 `RoleSystem` 消息同时包含未结任务状态行与插件注入块；插件返回错误时请求装配立即失败且不发出残缺模型请求（`TestTailDynamicContextCarriesOpenTasksAndPluginEnvironment`、`TestFailingEnvironmentInjectPluginRefusesRequestAssembly`）
