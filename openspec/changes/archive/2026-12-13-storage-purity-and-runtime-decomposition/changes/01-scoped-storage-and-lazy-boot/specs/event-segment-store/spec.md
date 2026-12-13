## ADDED Requirements

### Requirement: 单会话读写与热索引尾扫描范围隔离 [C3]

携带显式会话范围的事件提交判重、导航修复、按身份读取与单会话热索引尾扫描 SHALL 严格只访问目标会话范围，MUST NOT 打开或读取任何其他兄弟会话范围的热日志或历史日志。

#### Scenario: 活跃会话写入与尾扫描零触碰兄弟会话且隔离损坏兄弟

- **WHEN** 仓内存在多个休眠兄弟会话（其中某一兄弟会话的 `history.log` 中间帧已损坏），活跃会话经真实存储与运行入口提交新事件并执行未答尾扫描
- **THEN** 操作 MUST 成功完成，且对全部兄弟会话目录的热日志与历史日志内容读取次数均为 0（`TestScopedCommitAndUnansweredTailTouchZeroSiblings`、`TestScopedWriteIsolatesCorruptSiblingHistory`）
