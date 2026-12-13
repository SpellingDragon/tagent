# framework-prompt Specification

> **复核注记（2026-11-04 逐模块核对）**：本规范对已退役符号（`TagentAgent` / `EventBus` / `SessionProjection` / `PlainTool` / `SwappableModel` 等，全仓 Go 0 命中）的引用均为 MUST NOT 禁止项、历史实现注记或迁移期条款，**无现行 SHALL/MUST 建立在已退役符号上**；现行契约以 `assembly` 组合根 + 每地址常驻消费循环 + 装配期按声明分派为准。逐条映射见 `openspec/changes/archive/2026-11-03-runtime-architecture-convergence/evidence/10-doc-gap-register.md`。

## Purpose

本规范定义 framework-prompt 能力。ContextManager SHALL prepend a framework runtime description before the user-configured system prompt (from AGENTS.md/SOUL.md/etc).

## Requirements

### Requirement: tagent framework prompt injected before user system prompt

ContextManager SHALL prepend a framework runtime description before the user-configured system prompt (from AGENTS.md/SOUL.md/etc). The framework prompt describes: (1) async tool execution semantics and `[action_tool_result]` events, (2) `[evt_KEY|type]` event identifiers and recall tool usage, (3) context compression and `[context_compress]` summaries. This ensures the LLM understands tagent's event-driven mechanisms without requiring users to manually document them.

#### Scenario: Framework prompt prepended

- **WHEN** a TagentAgent is created with a user system prompt
- **THEN** the effective system prompt SHALL be: framework prompt + "\n\n" + user system prompt
- **AND** the framework prompt SHALL describe async tool, event identifiers, and context compression

#### Scenario: Framework prompt applies to all agents

- **WHEN** both the entry agent and sub-agents (action, knowledge, recall) are created
- **THEN** each agent's ContextManager SHALL prepend the framework prompt to its respective system prompt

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
