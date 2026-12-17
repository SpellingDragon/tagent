## ADDED Requirements

### Requirement: 非 ADR 负债文档与文档形状棘轮锁链彻底清零 [C1]

仓库长期文档面 SHALL 仅保留 `docs/adr/0001..0008.md`、极简根 `README.md` 与 `LICENSE`（运行期提示词资产 `resources/prompts/*.md` 照常保留）；历史沉积的 `openspec/specs/`、`docs/{wiki,api,demos,notes,archive,*.md}`、根 `GLOSSARY.md`/`README.en.md`/`CONTRIBUTING.md`/`CHANGELOG.md`、27 份生产内嵌 `skeleton_assert.go`、源码 `// 契约: docs/` 索引锁链及诱导语法博弈的文档/形状棘轮门禁 MUST 物理移除。

#### Scenario: 非 ADR 负债与形状棘轮清零且 ADR-0008 确立

- **WHEN** 扫描仓库文档树、生产 Go 文件与门禁脚本并测试 CLI 配置校验拒绝路径
- **THEN** 非 ADR 负债文档、生产 `skeleton_assert.go` 与文档锚锁链计数均为 0，`docs/adr/0008-static-assembly-and-uniform-contracts.md` 存在且 CLI 严格拒绝非法配置（`TestNonADRDocsAndShapeRatchetsPurgedWithADR0008Present`、`TestCLIRunRejectsInvalidConfigCleanlyAfterPurge`）

### Requirement: 拔除 ADR-0007 多代热更垂直柱并收敛为静态不可变绑定 [C2]

运行期多代热更机制（`GenRegistry`、`Publisher`、`Reload`、`ModelLease`/`LeaseRuntime`、`features/evolution` 在线发布审批门及 `/reload` HTTP 端点）MUST 物理移除；`runtime/state.Bindings` SHALL 在进程启动期一次性构建并以不可变只读形态服务全生命周期。

#### Scenario: 热更垂直柱清零且静态绑定只读安全

- **WHEN** 审计全仓热更符号与 `features/evolution` 根包，并构建静态 `Bindings` 进行并发读取与未知 Agent 查询
- **THEN** 热更符号与在线进化门包清零，静态 `Bindings` 零锁争用返回绑定并对未知 Agent 或空绑定具名拒绝（`TestADR0007HotReloadColumnPurgedAndBindingsImmutable`、`TestStaticBindingsRefuseUnknownAgentAndNilEntry`）
