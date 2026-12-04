# checkpoint-driven-retention 主线程复核（非独立审）

verifier: 主线程复核；非独立审，不作 S5/F 放行凭据

scope: 只读核对 `/Users/pengweiye/Documents/codes/tagent` 的 `openspec/changes/checkpoint-driven-retention` 当前规划、验收账、测试锚与 `origin/main=ab894c51` 源码事实；未修改产品代码，未运行 go test/build/长测、网络或上传。

inputs: round-1.md、round-2.md、当前顶层与三域 proposal/design/tasks/specs/closure/derived/claims、W0 红日志、本轮新增测试，以及 checkpoint/fold/consumer/state/boot 相关源码。

not-given: 独立子代理本轮不可用；`general-purpose` 与 `Plan` 均返回当前 provider 不接受其模型。未提供 W1–W4 实施 diff、绿日志或最终归档态，因此本复核不认证实施结果。

commands:
- `bash <skill>/scripts/validate.sh review <change>` exit=0
- `bash <skill>/scripts/validate.sh closure <01>` exit=0
- `bash <skill>/scripts/validate.sh closure <02>` exit=0
- `bash <skill>/scripts/validate.sh closure <03>` exit=0
- `bash <skill>/scripts/validate.sh claims <change> s5` exit=0
- `bash <skill>/scripts/validate.sh verify <change> s5` exit=0
- `openspec validate checkpoint-driven-retention --strict --no-interactive` exit=0
- `go vet ./assembly ./tests/integration/retention` exit=0
- `go test ./assembly -run '^TestHostDocumentDecodesDeployedYamlWithoutRemovedKeys$' -count=1 -v` exit=1；唯一红因为 plan 的 `ArchiveRoot` 为空

findings:
* round-1/round-2 的 High 已在规划层闭合：framework/session 恢复所有权分离、门禁删除消费者、完整地址折叠链、判定时快照。
* 主线程额外发现并已回写：旧 compress slice 不能按当前注册归属，因为 restore 发生在 seedReplay 前；改为会话切面读 checkpoint owner、framework 切面读同块 projection 映射，并在 `StateRegistry.RestoreState` 前归一化。
* 主线程额外发现并已回写：`restoreSessionCheckpoints` 必须按 partition+session 去重，`commitFence` 必须按完整 Address 等待；同 session 跨 agent 不能互相覆盖切面或扩大静点等待。
* 五键统一归 01.101，01.103 不再承担配置键删除，W1 自锁已解除。
* below-threshold 负锚已读真实持久索引+body；T1 已逐 fold 差分且红日志仍命中关闭前 run 级切面；ArchiveRoot 锚不再依赖 `HotLogMaxBytes`。

frontier: 仍需一次真正独立的 round-3 语义审；当前 provider 阻断，不能以本复核替代。

verdict: 阻断
