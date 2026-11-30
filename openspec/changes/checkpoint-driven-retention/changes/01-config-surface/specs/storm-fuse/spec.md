## REMOVED Requirements

### Requirement: 长上下文防线同挂人审

**Reason**: 长上下文熔断退役 [C11]。`FuseLimits.LongContextTokens`、`DefaultLongContextTokens`、`approxPromptTokens` 与 `fuseOver` 的长上下文分支一并删除。折叠已把历史压在 `context_window × compress_threshold` 以内，按估算 prompt 长度把整批调用挂人审是第二道控制。

**Migration**: 无需迁移。单响应调用上限（`max_calls_per_response`）与降级消息限长保持不变；配置面的旧键拒绝由 `config-hot-reload`「配置热更统一应用模型」承载。

## MODIFIED Requirements

### Requirement: 关闭态零行为差异

熔断未启用（`max_calls_per_response` 未取正值）时系统行为 SHALL 与熔断引入前逐字节等价。

#### Scenario: 兼容缺省

- **WHEN** `max_calls_per_response` 为 0（未启用）
- **THEN** 全量集成测试与基线一致
- **AND** 启用判据 SHALL 只看该值是否为正，MUST NOT 另设第二开关
