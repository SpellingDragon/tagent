# 审核包络 r3（修复 round-2 frontier 后的 F 阶段全量收尾独立验证，派发前冻结）

- changed: 修复 `round-2` 唯一阻断回归（`memory/ledger/{journal_kv,session_journal,segment_store,kv_original_store}.go`：基于会话范围单调 `store:seat` 的 `Partitions` 集合与归档历史存在性判定分区归属，并在已知 `OriginalRef.Owner` 时优先按 `durable.Session(owner)` 定点读取事件体，刷新 `acceptance/mutations/C2.patch`），使 `go test -race ./memory/ledger -count=1` 全包与 `C1`–`C10` 全部同绿
- invariants:
  - a `round-2` 的唯一 `frontier` 根因已彻底闭环：`TestSessionNavigationResidentIsBounded` 与 `./memory/ledger` 全包回归测试及 `C1`–`C4` 存储纯化与惰性启动锚测全部实测通过（exit=0）
  - b 全部 15 个叶任务均由 `validate.sh leaf done` 实证登记入 `acceptance/ledger.tsv`（`leaf status` 六域全满，`wave` 无就绪叶），`git status` 无散落临时产物且 `openspec/changes/archive/**` 零改动
  - c 插件契约单轨收敛至 `Instance{Name, Material}`、请求尾部动态上下文常驻注入与 `environment_block` 零兼容下线、`vectorLeg` 派生向量缓存三大行为域（`C5`–`C9` 及 S13 场景）全部实测通过
  - d `assembly/` 三大子系统下沉至 `runtime/{compress,delivery,checkpoint}` 与 `memory/replay` 后，新建非测试 `.go` 文件均不超过 500 行，`assembly/host_delivery.go` 不超过 500 行，`assembly/` 非测试总行数不超过 20,700 行（净减不少于 5,500 行），概念预算（`new<=59`、`exported_interfaces<=85`）与架构/持久真相/窗口边界/文档预算门禁全部通过（`C10` 与 `06.601`/`06.602` 实测通过）
  - e 全量收尾门禁闭环：`validate.sh review`、顶层与六域 `validate.sh closure`、`validate.sh constants`、10 份生产变异补丁 `C1.patch`–`C10.patch` 与全部静态代码及文档门禁均合规通过
- exclusions: 法定停点 F4 之后由用户明示授权才允许执行的 `git commit`、`git push` 与 `openspec archive`
- probe-budget: 最多 10 次只读探测（聚焦复核包络 SHA-256、`round-2` frontier 修复源码与 `TestSessionNavigationResidentIsBounded` + `C1`–`C10` + `06.601`/`06.602` 测试、行数与概念预算及 `validate.sh` 只读门禁，严禁修改仓库任何文件）
- stop: 包络 a–e 逐条给出实证凭据，真实阻断缺陷入 `frontier`，非阻断观察入 `observations`，无阻断缺陷则 `frontier` 填 `空`、`convergence` 填 `envelope-covered=yes;prior-root-causes=closed;frontier=empty;observations=disposed`、`verdict` 填 `放行`
