## ADDED Requirements

### Requirement: 历史日志中间损坏零截断与流式定点读 [C1] [C2]

会话范围打开时 SHALL 仅通过元数据检查确认历史日志文件是否存在而不读取文件内容；历史定位与按身份读取 SHALL 通过流式帧偏移索引与定点区间读取获取目标记录而不驻留整份历史文件字节；当历史日志存在帧校验损坏时，系统 MUST 保持磁盘原始字节不变并具名返回归档损坏错误，仅在前缀帧全部完好且末尾残留未完成短尾并持有写权时方可截断短尾。

#### Scenario: 中间帧损坏保留原字节并具名拒绝

- **WHEN** 某会话 `history.log` 中间帧发生字节翻转且其后仍存完好帧，随后通过 `OpenTier` 或按身份读取触及该会话历史
- **THEN** 调用 MUST 返回包装 `ErrArchiveCorrupt` 的错误，且磁盘上 `history.log` 的文件大小与全部原始字节保持不变（`TestHistoryMiddleCorruptionPreservesBytesAndRefuses`）

#### Scenario: 范围打开零读历史且点读定点读取

- **WHEN** 打开已存在 `history.log` 的会话范围并执行单条历史事件按身份点读
- **THEN** 打开范围阶段对 `history.log` 的内容读取字节数为 0，点读仅按帧偏移读取目标帧而不驻留整份历史文件切片（`TestHistoryOpenReadsZeroBytesAndStreamsPointRead`）
