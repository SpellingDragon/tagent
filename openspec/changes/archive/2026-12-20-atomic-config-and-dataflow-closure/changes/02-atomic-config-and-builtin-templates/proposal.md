# Proposal: 02-atomic-config-and-builtin-templates

## Why

M2: 原子化全可选配置词表、//go:embed 内建固定模板库与唯一多根文件沙箱：以 //go:embed 将 resources/prompts 编译为内建固定备用模板库；重构 api/config 单一原子化 Declaration/AgentSpec（支持全数据项可选、SystemPrompt{Files,Text}、SkillDirs、MaxCallsPerResponse 指纹、tools 裸名宿主工具与 {agent: id} 委派简写、MergePluginMounts 消减合并，物理删除 Refs/ParentID/TaskPolicy/Endpoint/MaxToolIterations 幽灵与重复字段及失实注释）；从 tool/knowledge 移除重复 ReadFileToolName 与 ReadRoot 使 read_file 唯一归属 tool/file 多根沙箱

## What Changes

- `02.201`：在 resources/prompts 下建立 //go:embed 内建只读固定模板备用包（提供 Lookup/MustLookup/Names）；在 api/config 中确立单一原子化 Declaration 与 AgentSpec 并导出 LoadDeclaration/ParseDeclaration 严格解码入口（接通 decodeDeclaration，新增全可选 PromptSpec{Files,Text}、SkillDirs、指纹纳入 MaxCallsPerResponse 与 SkillDirs，保留 runtime/state 与 runtime/agent 在役引用的 FileRef/FileKindPrompt/FileKindSkill，tools 支持裸字符串宿主工具简写与 {agent,as,description,description_file,event_params} 委派简写并校验互斥项，实现 MergePluginMounts 处理顶层与 Agent 级 -name 剔除、同名 with 覆盖及 context_window>0 单一窗口校验，物理移除 Refs 及伴生 clone.go#ToolRefs、ParentID、TaskPolicy、ToolRef.Endpoint 与 AgentSpec.MaxToolIterations 并对传入已删键报 ErrUnknownConfigKey，修正 config.go 失实默认插件注释与包头跨包导入注释）
- `02.202`：从 tool/knowledge 中物理移除重复的 ReadFileToolName 与 Options.ReadRoot（knowledge 仅纯粹负责 skill_search 与 skill_load），加固 tool/file 确保只读授予 read_file 时在 BaseDir 与全部额外 ReadRoots 上完整兑现多根只读沙箱且越界路径具名拒绝；同步清理 tool/exec/state.go 中零调用的非导出死方法 (Owner).complete

## 边界与依赖

- 依赖：无
- 被依赖方：无
- 接口面：resources/prompts.{Lookup,MustLookup,Names}；api/config.{Declaration,AgentSpec,PromptSpec,ToolRef,PluginMount,MergePluginMounts,Fingerprint}；tool/file.{New,Names}；tool/knowledge.{New,SkillSearchToolName,SkillLoadToolName}
- 禁止：禁止在配置中保留两套重叠沙箱键（read_root）或两套轮数键（max_tool_iterations）；禁止静默忽略显式指定但不存在的提示词文件；禁止 tool/knowledge 继续注册 read_file
