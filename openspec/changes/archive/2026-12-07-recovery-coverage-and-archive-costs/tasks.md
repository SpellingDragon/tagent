# 任务：会话 WAL 与消费者检查点

只编排：叶进度由 `validate.sh leaf status` 从各域 tasks.md 派生，一级不列叶；启动门＝00.100 红证已取；波次＝域解锁（域内叶按前置串行，域间触碰集不相交可并发）。

## 依赖

```mermaid
graph TD
  A[00.100 红证] --> B[01 会话归属与文件]
  B --> C[02 消费者检查点]
  C --> D[03 保留与恢复]
  D --> E[04 验收与文档]
```

## 域清单

- [x] 01-session-store 会话归属与文件（`changes/01-session-store`）
- [ ] 02-consumer-checkpoints 消费者检查点（`changes/02-consumer-checkpoints`；前置 01）
- [ ] 03-session-retention 会话保留与恢复（`changes/03-session-retention`；前置 02）
- [ ] 04-acceptance 生产验收与文档（`changes/04-acceptance`；前置 03）

## 收尾

- [x] F1 契约零改动：`git diff a92f245b..HEAD -- specs docs/api` 为空
- [x] F2 全量门禁 exit 0（含 `validate.sh review`、四域 `sub`、`claims f`、`verify f`）
- [x] F3 DoD 逐条：直译锚红转绿双证据 + 独立验证报告 + 真机证据绑定
- [x] F4 归档与导览：`openspec archive` 后 run-id 逐字符核对，F 勾选先于归档
