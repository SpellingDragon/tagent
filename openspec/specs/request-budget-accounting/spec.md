# request-budget-accounting Specification

## Purpose
定义最终请求的装配：固定提示与折叠后的投影整包发出，客户端不再对输入做预算裁决——不按窗口比例预留输出余量、不以估算 token 数拒发、不裁剪动态面；`context_window` 只作投影装配上限，输出限只发给 provider，超出 provider 容量的请求按既有失败终态与 failure-notice 落链。

## Requirements
### Requirement: 单次请求声明快照
模型请求的工具声明 SHALL 在本次调用内冻结并被装配与采集共同消费；真实执行工具及其生命周期 MUST NOT 被声明快照替换。

#### Scenario: 文件描述变化与同次调用
- **WHEN** 工具描述源在两次调用间发生变化
- **THEN** 每次调用内部装配/SDK 请求/采集声明一致，下一次可见新值。

### Requirement: 请求按折叠后投影整包发出

最终请求 SHALL 由固定提示与折叠后的投影组成，客户端 MUST NOT 对输入做预算裁决：不按窗口比例预留输出余量、不以估算 token 数拒发、不裁剪动态面（skills 与环境块）[C10]。投影的装配上限 SHALL 保留并等于 `context_window`：超出上限的历史条目降为带事件键的票据，MUST NOT 进入请求。`max_tokens` 输出限 SHALL 只经 `decorate` 发给 provider，MUST NOT 从 `ContextWindow` 容量中扣除。超出 provider 容量的请求 SHALL 由 provider 拒绝，并按既有失败终态与 failure-notice 落链。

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

### Requirement: 单一压缩及安全消费
历史压缩 SHALL 只由现行判定—执行—恢复链承担：`AgeFoldPlugin.ObserveCommit` 判定并提交 `compress.request`，`CompressionConsumer.Execute` 读该 request 执行 `FoldByAge` 并提交 `compress.product`；同轮内外取同一窗口快照（FoldWindow）。最终模型门禁 MUST 保留凭据与惰性语义，不允许 provider 隐藏裁剪充当本能力。

#### Scenario: 未进入模型或未消费迭代器
- **WHEN** 请求未实际进入模型
- **THEN** 不吞一次性恢复提示、不产生第二套压缩。

### Requirement: 同步摘要可界定等待
真折叠摘要 SHALL 共用局部总deadline，默认5秒；超时回退已有工程票据/旧叙事，父取消停止当轮。MUST NOT 后台迟到覆盖新投影。

#### Scenario: 摘要超时与父取消
- **WHEN** 卡片或叙事生成停滞，或父ctx取消
- **THEN** 前者有界降级且票据保留，后者不继续主模型请求。

### Requirement: usage 尾包归约与单终局消费

模型流末尾携带的 usage（token 用量）尾包 SHALL 归约进**同一**终局消费路径（`Outcome.Usage`），MUST NOT 触发独立第二轮请求或第二循环；每个被观察响应 SHALL 在该终局归约里恰好结算一次，重复值按两次观察计入两次，MUST NOT 第三次计入或各起一份账目。

usage 尾包 SHALL 与未实际进入模型的请求区分：请求未实际进入模型（装配失败、取消或 provider 未受理）时 MUST NOT 消费 usage、MUST NOT 吞掉一次性恢复提示。归约入口 SHALL 单一；异常尾包 SHALL 明确呈现，MUST NOT 静默丢弃。

#### Scenario: 尾包单次消费

- **WHEN** 一次流在末尾给出 usage 尾包
- **THEN** 用量结算 SHALL 恰好计入一次，尾包不再另起一轮请求

#### Scenario: 重复 usage 并入同一归约

- **WHEN** 同一响应被重复观察两次
- **THEN** 用量 SHALL 计入两次，MUST NOT 第三次计入或另起一轮请求

#### Scenario: 未实际进入模型不消费 usage

- **WHEN** 请求未实际进入模型（装配失败、取消或 provider 未受理）
- **THEN** MUST NOT 消费 usage、MUST NOT 吞掉一次性恢复提示

#### Scenario: 异常尾包可观测

- **WHEN** usage 尾包格式异常
- **THEN** 异常 SHALL 明确呈现（含日志），MUST NOT 静默丢弃后默认成功
