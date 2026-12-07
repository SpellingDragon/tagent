## MODIFIED Requirements

### Requirement: 冷启动恢复原文、归属与后续使用 [C11]

会话重启 SHALL 从其自己的 WAL 和可恢复消费者切片恢复原文、归属、工具调用与结果配对；不得要求读取其他会话的完整历史作为本会话恢复前提。恢复后的实际请求 SHALL 使用恢复材料，历史原文仍经授权、按身份原样召回，不能以快照或定位表替代事实正文。

#### Scenario: 恢复材料进入后续执行

- **WHEN** 一个会话在其 WAL 收缩后重启并收到下一个真实输入
- **THEN** 该会话的未完成状态 SHALL 恢复，后续执行使用其恢复材料
- **AND** 其他会话的文件和历史不参与这次恢复（`TestSessionRecoveryDoesNotNeedFrameworkCheckpoint`）

#### Scenario: 原文按身份读取

- **WHEN** 已退出活动 WAL 的历史事实经召回或身份读取被请求
- **THEN** 返回其原文字节与真实归属，错误保持缺失、损坏与不存在的区别
- **AND** 正常恢复不得为了这个按需读取预载全部历史（`TestSessionHistoryReadPreservesFacts`）
