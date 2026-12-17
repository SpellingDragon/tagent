# Proposal: 01-debt-purge-and-hotreload-removal

## Why

M1: 非 ADR 负债文档/锁链门禁剥离与 ADR-0007 热更垂直柱拔除：物理清除全部非 ADR 负债文档、5 条文档与形状棘轮门禁、1712 行伪契约索引注释、27 份生产内嵌 skeleton_assert 断言文件以及纵贯 5 域的 ADR-0007 运行期多代热更垂直柱（立 ADR-0008 与极简 README.md），将 runtime/state.Bindings 收敛为启动期静态不可变绑定

## What Changes

- `01.101`：立 docs/adr/0008-static-assembly-and-uniform-contracts.md 与百行内极简根 README.md，物理删除全部非 ADR 负债文档（旧 openspec/specs、旧滞留 changes 与 archive、docs/{wiki,api,demos,notes,archive,*.md}、根 GLOSSARY/README.en/CONTRIBUTING/CHANGELOG）、27 份生产内嵌 skeleton_assert.go、全仓 `// 契约: docs/` 索引注释及 5 条文档/形状棘轮门禁（同步精简 scripts/gates/lint.sh、pre-commit、comment_policy、codetools 与 GitHub workflows）
- `01.102`：物理拔除 ADR-0007 运行期多代热更垂直柱：移除 runtime/state/{genregistry,publish,retire,lease,baseline}.go、features/evolution 根包在线发布审批门、features/rl/{lease_model,lease_observer,replacement}.go、tool/exec/tmux_generation.go、api/event/{config_change,model_replacement}.go（同时将 assembly/request.go fileFixer 文件事实平移为纯净静态文件事实事件类型，保持文件事实落盘能力无损直至 06.601 收紧其错误闭锁）、api/config 热更差分、assembly/{host_reload,commit,prepare}.go、cli /reload 端点与 examples/wechat-bot/config_watch.go，将 runtime/state.Bindings 收敛为启动期一次性构建的不可变只读绑定表

## 边界与依赖

- 依赖：无
- 被依赖方：02-uniform-core-contracts
- 接口面：cli.NewCLI / cli.Main / runtime/state.Bindings / runtime/state.NewBindings
- 禁止：禁止删改 docs/adr/0001..0007.md 既有历史记录（以新增 0008 显式取代 0007）、禁止误删运行期 resources/prompts/*.md 资产或保留的 tool/spec 包、禁止残留任何生产包 skeleton_assert.go 或 /reload 热更入口
