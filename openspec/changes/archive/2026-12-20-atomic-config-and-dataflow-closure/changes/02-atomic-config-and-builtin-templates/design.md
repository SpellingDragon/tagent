# Design: 02-atomic-config-and-builtin-templates

以 //go:embed 将 resources/prompts 编译为内建固定备用模板库；重构 api/config 单一原子化 Declaration/AgentSpec（支持全数据项可选、SystemPrompt{Files,Text}、SkillDirs、MaxCallsPerResponse 指纹、tools 裸名宿主工具与 {agent: id} 委派简写、MergePluginMounts 消减合并，物理删除 Refs/ParentID/TaskPolicy/Endpoint/MaxToolIterations 幽灵与重复字段及失实注释）；从 tool/knowledge 移除重复 ReadFileToolName 与 ReadRoot 使 read_file 唯一归属 tool/file 多根沙箱

- `02.201` 触碰集：`resources/prompts`, `api/config`
- `02.202` 触碰集：`tool/exec`, `tool/file`, `tool/knowledge`
