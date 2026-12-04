## REMOVED Requirements

### Requirement: 完整预算输入与诚实精度

**Reason**: 预算门退役 [C10]。`context_window` 不再触发请求预算裁决：折叠保证投影体积低于 `context_window × compress_threshold`，请求按折叠后的投影整包发出，客户端不再按输入预算裁剪可让位材料或拒发。该条款的 `replay_window` 三分与预算门乙语义随 `replay_window` 键删除一并失效。

**Migration**: `assembly/request.go` 不再调用 `WithBudget`；`runtime/agent` 的 `requestBudgetPolicy`、`inputBudget`、`ErrRequestBudgetExceeded` 与超限拒发路径删除。超出 provider 容量的请求由 provider 拒绝，按既有失败终态与 failure-notice 落链，不新增通道。`max_tokens` 输出限仍经 `decorate` 发给 provider。现行行为见本 delta 的 ADDED「请求按折叠后投影整包发出」。

## ADDED Requirements

### Requirement: 请求按折叠后投影整包发出

最终请求 SHALL 由固定提示与折叠后的投影组成，客户端 MUST NOT 对输入做预算裁决：不按窗口比例预留输出余量、不以估算 token 数拒发、不裁剪动态面（skills 与环境块）[C10]。投影的装配上限 SHALL 保留并等于 `context_window`：超出上限的历史条目降为带事件键的票据，MUST NOT 进入请求。`max_tokens` 输出限 SHALL 只经 `decorate` 发给 provider，MUST NOT 从任何输入预算中扣除。超出 provider 容量的请求 SHALL 由 provider 拒绝，并按既有失败终态与 failure-notice 落链。

#### Scenario: 固定提示与折叠后投影全量入请求

- **WHEN** agent 声明 `context_window` 且请求装配完成，折叠后投影未超装配上限
- **THEN** 请求 SHALL 含完整固定提示与折叠后的全部投影条目，不因估算 token 数被裁剪

#### Scenario: 装配上限仍把超限历史降为票据

- **WHEN** 投影体积超过 `context_window`（折叠尚未完成或 age fold 被禁用）
- **THEN** 超出上限的投影条目 SHALL 降为票据，MUST NOT 进入请求

#### Scenario: 无预算拒发

- **WHEN** 估算的输入 token 数超过 `context_window`
- **THEN** 客户端 SHALL NOT 拒发；请求 SHALL 由固定提示与通过装配上限的投影整包发送，不因总估算 token 拒发

#### Scenario: 输出限只发 provider

- **WHEN** agent 声明 `max_tokens: 8000`
- **THEN** `GenerationConfig.MaxTokens` SHALL 为 8000，且输入侧 SHALL NOT 预留任何余量
