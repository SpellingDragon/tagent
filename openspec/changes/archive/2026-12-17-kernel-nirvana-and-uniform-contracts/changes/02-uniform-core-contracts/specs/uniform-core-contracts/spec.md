## ADDED Requirements

### Requirement: 核心存储、管线拦截与参数化模块挂载统一度量衡契约 [C3]

`api/durable` SHALL 定义唯一的 `FactStore` 与 `FactRecord` 存储契约（涵盖原子批追加、按身份点读、按字节区间分段读、按 `Scope` 元数据扫描与历史切卷）；`api/plugin` SHALL 以单一 `Verdict`（`Allow`/`Hold`/`Deny`）与同构 `PreHook`/`PostHook` 串联请求、调用与交付管线（任一 `Deny`/`Hold`/错误立即短路 `FailClosed`），并提供参数化 `Module`/`Bundle` 工厂契约配合 `api/config.PluginMount` 自解码插件参数。

#### Scenario: 同构钩子串联组合与参数化模块挂载闭环

- **WHEN** 串联多个同构 `PreHook`/`PostHook` 并通过 `DecodeStrict` 解析裸名与带 `with` 参数的 `plugins` 清单构建 `Module`
- **THEN** 钩子按序变换并在 `Deny`/`Hold`/错误处立即短路 `FailClosed`，参数化模块正常解码且非法参数被具名拒绝（`TestUniformCoreContractsComposeHooksAndParameterizedModules`、`TestUniformPipelineFailsClosedOnDenyHoldAndModuleBuildError`）

### Requirement: 零豁免 (consumer, scope) 二维水位与显式空态恢复协议 [C4]

`runtime/checkpoint` SHALL 对全部有状态消费者（无任何内置 `fallbackSlices` 豁免）按 `(consumer, scope)` 独立维护单一恢复水位与显式状态载荷；当消费者在某 `Scope` 待办项归零时 MUST 写入显式空状态载荷（不得省略切片），恢复时 MUST 按 `(consumer, scope)` 整块替换该作用域状态并仅回放水位之后事实，缺失自身二维切点的作用域 MUST 对该消费者从头回放。

#### Scenario: 跨会话新消费者零漏回放且显式空态清空旧状态

- **WHEN** 会话 A 拥有新消费者切片、会话 B 仅有不含该消费者的旧切片、会话 C 已落显式空状态切片后执行恢复，或注入损坏切片字节
- **THEN** 新消费者在会话 B 完整回放历史、会话 C 旧状态被显式空态整块清空，且损坏切片载荷被具名拒绝（`TestUniformStatefulConsumerTracksPerScopeMatrixAndExplicitEmptyState`、`TestUniformStatefulConsumerRefusesCorruptSlicePayload`）
