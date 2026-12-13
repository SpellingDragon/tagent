## ADDED Requirements

### Requirement: 冷启动按框架切点水位惰性打开休眠会话热日志 [C4]

正常冷启动恢复期间，系统 SHALL 先仅打开框架范围读取最新框架检查点，并仅对存在未结跨会话工作或热日志字节水位异于框架切点记录的会话打开热日志恢复增量；对其余静态休眠会话的热日志与全部会话的历史日志 MUST 保持零打开与零内容读取，直至该休眠会话首次被运行或查询入口按范围访问时按需打开并恢复其会话状态。

#### Scenario: 静态休眠会话冷启动零打开且首次访问惰性恢复

- **WHEN** 多会话干净关闭落盘框架检查点后重新冷启动，且启动期间未访问休眠会话
- **THEN** 冷启动期间静态休眠会话的 `journal.log` 与全部 `history.log` 读取字节数均为 0，后续首次调用休眠会话时透明恢复其完整会话投影与历史可读性（`TestColdBootSkipsDormantSessionWALsAndRestoresLazily`）

#### Scenario: 框架切点后发生追加的脏会话启动即恢复

- **WHEN** 某会话在框架检查点落盘后又追加了新事实并发生非干净重启
- **THEN** 冷启动检测到该会话 `journal.log` 字节水位变化并立即打开其热日志恢复切点后增量事实（`TestColdBootRecoversDirtySessionPastFrameworkCut`）
