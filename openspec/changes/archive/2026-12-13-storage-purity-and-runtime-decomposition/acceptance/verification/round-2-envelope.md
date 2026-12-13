# 审核包络 r2（F 阶段全量实现、门禁与变异击杀独立验证，派发前冻结）

- changed: 完成多级变更 `openspec/changes/storage-purity-and-runtime-decomposition` 全部六域 15 叶（01.101–06.602）生产实现、三个下沉子系统（`runtime/compress`、`runtime/delivery`、`runtime/checkpoint` 与 `memory/replay/fold_view.go`）、`docs/api` 快照与长期文档同步、`C1`–`C10` 绿证与十份生产变异补丁 `acceptance/mutations/C1.patch`–`C10.patch`
- invariants:
  - a 全部 15 个叶任务均由 `validate.sh leaf done` 实证登记入 `acceptance/ledger.tsv`（`leaf status` 六域全满，`wave` 无未完就绪叶），`git status` 无散落临时产物且未触碰 `openspec/changes/archive/**`
  - b 存储范围纯化与冷启动惰性恢复闭环：`openSessionHistory` 零读探测、中间帧 CRC 损坏零截断返回 `ErrArchiveCorrupt`、流式 `ReadAt` 定点读、单会话提交与尾扫描及宿主交付恢复严格按 `Scope` 隔离兄弟会话、冷启动按框架切点二元字节水位跳过静态休眠会话并在首访按需恢复（C1–C4 实测全绿）
  - c 插件契约单轨收敛至 `Instance{Name, Material}`：全仓生产插件与 `examples/contract/api_plugin` 零 `Port()` 双轨残留，`docs/api` 快照中 `Port() Port` 已缺席（C5 实测全绿）
  - d 请求尾部动态上下文常驻注入与 `environment_block` 零兼容下线：前部仅保留历史会话投影与当轮轨迹，提示词、可见技能、可用插件清单、未结任务状态与 `Pipeline.InjectEnvironment` 统一置于尾部 `RoleSystem` 消息且热改提示词不扰动历史前缀字节，严格解码与 `Boot` 均具名拒绝 `environment_block`，覆盖 S13 场景（C6–C8 实测全绿）
  - e `StoreSearcher.vectorLeg` 派生向量缓存以存活事件引用与文本 SHA-256 摘要为唯一权威，重复查询零重算 `Embed`、撤回与摘要变更即时失效重建、严守分区授权且故障干净降级（C9 实测全绿）
  - f `assembly/` 压缩折叠、交付结算与检查点协调三大子系统下沉至 `runtime/{compress,delivery,checkpoint}`：新建非测试 `.go` 文件均不超过 500 行，`assembly/host_delivery.go` 不超过 500 行，`assembly/` 非测试总行数降至 20,700 行以下（较 26,211 净减 >= 5,500 行），概念预算棘轮（`new<=59`、`exported_interfaces<=85`）、`architecture.json`、`durable_truth.json`、`window_bounds.json`、`race_check.sh` 与 `doc_budget.json` 全部通过（C10 与 `06.601`/`06.602` 实测全绿）
  - g 全量收尾门禁闭环：`validate.sh review`、顶层与六域 `validate.sh closure`、`validate.sh constants`、`validate.sh claims f`（C1–C10 绿证与变异击杀）及代码门禁均退出码 0
- exclusions: 法定停点 F4 之后由用户明示授权才允许执行的 `git commit`、`git push` 与 `openspec archive`
- probe-budget: 最多 14 次只读命令或文件读取（直接批量核验包络哈希、工作树状态、行数与概念预算、关键测试回归及 `validate.sh` 门禁，严禁修改、创建或删除仓库任何文件）
- stop: 包络 a–g 逐条给出实证凭据，真实阻断缺陷入 `frontier`，非阻断观察入 `observations`，无阻断缺陷则 `frontier` 填 `空`、`convergence` 填 `envelope-covered=yes;prior-root-causes=closed;frontier=empty;observations=disposed`、`verdict` 填 `放行`
