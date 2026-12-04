# 主线程复核（非独立审）

verifier: 编排者主线程复核（非独立审；子代理 round-7 因 provider HTTP 429 失败，限额于 2026-11-28 07:03:35 重置）
scope: 复核 round-6 的 01.104 修复：CommitFactFor 的 After pass 可达性、Run.loop 访问、事实身份、发布时序与重排后的依赖图
inputs: runtime/agent/loop.go:738-800；assembly/run.go:265,863-866,3920-3950；assembly/host_reload.go:288-320；api/event/config_change.go:139-208；assembly/plugin_catalog.go:330-370；openspec/changes/checkpoint-driven-retention/**（当前工作区）
not-given: 独立子代理复核；任何测试、python 门禁与 openspec validate；实施代码
commands:
- `sed -n '738,800p' runtime/agent/loop.go` → exit 0
- `git grep -n 'loop.*agent.Loop' -- assembly/run.go` → exit 0
- `sed -n '288,320p' assembly/host_reload.go` → exit 0
- `sed -n '139,208p' api/event/config_change.go` → exit 0
- `sed -n '330,370p' assembly/plugin_catalog.go` → exit 0
- `grep -rn`（计划依赖图与前置核对）→ exit 0
frontier: 主线程复核未发现高/中阻断项；round-7 独立审结论仍待 provider 限额恢复后重派。
verdict: 主线程可继续至人审门；独立审门未关闭。

## 已核对

- `Loop.CommitFactFor` → `commitFactKey`：事实提交成功后直接调用 `l.afterPass`（`loop.go:738-795`），后者按 agent 取 pipeline 并同步执行 `pipeline.After`。binding 事实改走此入口后，run 级 PostCommit 观察者可达。
- `Run.loop *agent.Loop` 存在（`run.go:265`）；`noteModelConfigurationChange` 已有 `r.loop.CommitFactFor(ctx, agentID, fact.Event(...))` 的同类先例（`run.go:3937`）。01.104 的 `h.run.loop.CommitFactFor` 形态可实现。
- `ConfigChangeFor` 以 agent/dimension/generation/description 计算稳定 `cfg-…` ID，`ConfigChange.Event` 把同一 ID 写入 `Event.Key`，Owner 为 `Address{AgentID: c.AgentID}`。改走 loop 不改身份与 owner，重投仍按同 key 去重。
- 发布先于落链：`host_reload.go:292` 的 `publishDeclared` 已完成，`run.go:863-866` 已把 `r.current` 换成新 Plan；随后才安装 leases/models/specs/h.doc，最后到 `host_reload.go:316-317` 落链。`CommitFactFor` 的 After pass 是同步调用，观察者按 `r.current` 重算得到新声明；后续再发布会使用更新声明，属良性。
- 依赖图：01.103 = {01.102, 01.104}；02.201 = {01.102, 01.103, 01.104, 02.202}；02.203 = {01.101, 02.201}；02.204 = {02.203, 02.201, 01.102}；03.302 = {01.101, 01.102, 01.103, 02.203，验证前置 03.301}；03.303 = {01.102, 01.103, 01.104, 02.201, 02.202, 02.203, 03.302}。ORCHESTRATION 触碰表、tasks.md 清单与 mermaid、design.md D3、02 proposal.md 一致（03.302 的验证前置已在 ORCH 行注明）。
