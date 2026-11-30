## MODIFIED Requirements

### Requirement: 预算契约文档同步

`golden/runtime/window_bounds.json` SHALL 是部署可调预算类旋钮（token 窗口、字节预算、时间间隔、计数节奏）的唯一登记表，其键集只减不增 [C7]。新增登记项 MUST 同时在 `raises` 中登记，并携 `independent_need`（独立于该旋钮存在的需求）与 `counterfactual`（删掉谁会真的坏）两个非空字段；`memory`、storage、agent 预算段新增未登记的数值字段 SHALL 被门拒绝。门类教义（`check_window_bounds.py`）SHALL 与注册表一致，并 SHALL 拒绝决定 checkpoint 时机、封段或搬迁的未登记常量或键。`docs/GLOSSARY.md` 与主 spec SHALL 不再出现已删除的五个预算键与两个 checkpoint 节奏常量。

主 spec 中由 `config-surface-normalization` 转正的预算门乙条款 SHALL 由本变更显式 REMOVED 或 MODIFIED 取代。`orchestration`「契约守护」的历史 body MUST NOT 改写，只在其 Scenario 后附一段勘误指向 `request-budget-accounting` 现行权威。

#### Scenario: 未登记项与缺 counterfactual 均被门拒

- **WHEN** 一个提交向 `window_bounds.json` 新增登记项但没有 `raises` 登记或缺 `counterfactual`，或 `AgentSpec`/storage tier 声明新增 `int`/`int64`/`time.Duration` 字段而注册表无对应条目
- **THEN** `check_window_bounds.py` SHALL exit 非零并具名指出缺哪一项或指出字段路径

#### Scenario: 已删概念零残留

- **WHEN** grep 主 spec、`docs/GLOSSARY.md`、`docs/wiki` 与 `CHANGELOG.md` 中的五个已删键与两个节奏常量
- **THEN** SHALL 零命中（冻结归档、`check_window_bounds.py` 的拒绝词表、勘误段与回退说明除外——`CHANGELOG.md`/`docs/OPERATION.md` 记录删除与回退前置所必需的提及不算残留）

#### Scenario: 勘误不改写历史

- **WHEN** 核对 `orchestration`「契约守护」的 body
- **THEN** 其字节 SHALL 与本变更归档前一致，勘误 SHALL 以独立段落追加
