## MODIFIED Requirements

### Requirement: `plugins:` 声明定制内置并响亮失败

agent 声明 SHALL 经通用 `plugins:` 序列定制其插件集：缺省（无该键或空序列）SHALL 挂载全部 agent 级内置；声明项 `name` SHALL 点亮该内置，`-name` SHALL 禁用该内置；声明 SHALL NOT 具备白名单语义（一行无关声明 SHALL NOT 关掉其余内置）。宿主方言 SHALL 声明该键并把它写入 agent 规格，生产代码 SHALL 逐项迭代声明名集求值（配置包自身的编解码、克隆与指纹映射 SHALL NOT 计为消费方）。空名、目录未注册名、以及作用域属 run/host 级的内置名出现在 agent 声明中 SHALL 在装配期以该名字具名拒绝并列出可选 agent 级内置；`plugins:` 的值 SHALL 是序列，SHALL NOT 把标量当单元素接纳。age fold 的挂载条件 SHALL 是已声明的 `context_window`（正的 session 上下文容量）[C3]；MUST NOT 以任何回放窗键作为挂载条件。

#### Scenario: 禁用内置

- **WHEN** 某 agent 声明 `plugins: ["-age-fold"]` 且其 `context_window` 大于零
- **THEN** 该 agent 的插件管线 SHALL 不含 age fold，SHALL NOT 因缺省而继续挂载
- **AND** 其余 agent 级内置 SHALL 照缺省挂载

#### Scenario: 点亮幂等

- **WHEN** 某 agent 声明 `plugins: [age-fold]`
- **THEN** 该 agent 的插件管线 SHALL 恰含一个 age fold 实例（SHALL NOT 因声明叠加出两个）

#### Scenario: 未注册名与越域名响亮失败

- **WHEN** 声明列出一个没有任何插件注册的名字，或列出 run/host 级内置名
- **THEN** 装配 SHALL 以该名字具名拒绝本次构造，并说明其作用域或列出可选内置
- **AND** SHALL NOT 静默丢弃该项、SHALL NOT 以空实例顶替

#### Scenario: 标量声明被拒绝

- **WHEN** 文档写下 `plugins: age-fold`（标量而非序列）
- **THEN** 配置解码 SHALL 具名拒绝
- **AND** SHALL NOT 把标量当作单元素序列接纳

#### Scenario: 只声明 context_window 即挂载

- **WHEN** 某 agent 声明 `context_window: 4096`（正值）且未写 `plugins:`
- **THEN** 其插件管线 SHALL 含 age fold，折叠阈值 SHALL 等于 `4096 × compress_threshold`
- **AND** 挂载判定 SHALL 只看该值是否为正，MUST NOT 另设第二开关或要求任何回放窗键
