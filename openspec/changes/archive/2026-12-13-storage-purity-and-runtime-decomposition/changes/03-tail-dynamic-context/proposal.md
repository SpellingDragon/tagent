# Proposal: 03-tail-dynamic-context

## Why

M3: 请求尾部动态上下文统一常驻注入与 environment_block 下线：零兼容移除 environment_block 开关，将系统提示词、可见技能正文、可用插件清单、未结任务执行情况与 Pipeline.InjectEnvironment 统一迁入请求尾部常驻 RoleSystem

## What Changes

- `03.301`：零兼容移除 config.AgentSpec.EnvironmentBlock 及解码、指纹、热重载比对与概念预算中的 environment_block 键
- `03.302`：将系统提示词、可见声明技能与已加载技能正文及可用 tools/skills/mcp 环境节迁入尾部常驻 DynamicSystem，令前部仅保留历史会话投影
- `03.303`：在尾部 Environment 重接未结任务执行情况并在 requestAssembly 生产接线 Pipeline.InjectEnvironment（失败闭锁），同步更新 scenarios.json S13 与集成测试

## 边界与依赖

- 依赖：02-plugin-material-convergence
- 被依赖方：05-assembly-subsystem-extraction
- 接口面：api/config.DecodeStrict / assembly.RequestSnapshots / api/plugin.Pipeline.InjectEnvironment
- 禁止：禁止在配置面保留 environment_block 开关、禁止动态提示词或技能变更扰动前部历史会话前缀、禁止吞掉 EnvironmentInject 错误
