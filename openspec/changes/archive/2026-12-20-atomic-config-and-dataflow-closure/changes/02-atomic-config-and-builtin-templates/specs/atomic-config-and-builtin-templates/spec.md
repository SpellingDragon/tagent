# atomic-config-and-builtin-templates：02-atomic-config-and-builtin-templates

#### Scenario: 单一原子化 Declaration 词表、裸名/委派工具简写、MergePluginMounts 消减规则与 //go:embed 内建固定模板库 [C3]
- 当 解码省略所有可选段的极简声明、使用裸工具名与 {agent: id} 委派简写、引用 builtin:<name> 内建模板、执行顶层与 Agent 级插件合并，或传入已删除的幽灵/重复键（refs/parent_id/task_policy/endpoint/max_tool_iterations）及互斥字段
- 则 内建模板库可精确查找全部编译入库的标准模板，极简配置与简写语法无损归一化且 max_calls_per_response/skill_dirs 纳入唯一指纹，MergePluginMounts 正确处理 -name 剔除与同名 with 覆盖，一切已删冗余键与 prompt+prompt_file 同写冲突均以 ErrUnknownConfigKey 或具名配置错误拒绝

#### Scenario: tool/knowledge 剥离重复 read_file 使 read_file 唯一归属支持 BaseDir+ReadRoots 的 tool/file 多根沙箱 [C4]
- 当 装配同时包含 BaseDir 与多个额外 ReadRoots 的文件工具面调用 read_file，或构建仅负责 skill_search/skill_load 的 knowledge 工具面
- 则 tool/knowledge 仅暴露 skill_search 与 skill_load 而不再注册或抢占 read_file，tool/file 的 read_file 可正常读取 BaseDir 与全部 ReadRoots 内文件并对沙箱外路径具名拒绝
