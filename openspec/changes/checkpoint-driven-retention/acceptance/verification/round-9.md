# checkpoint-driven-retention 独立语义审查（round 9）

verifier: 独立审查者 ≠实施者；只读
scope: 仅审查 `/Users/pengweiye/Documents/codes/tagent` 的 `openspec/changes/checkpoint-driven-retention` 当前工作树，基线为 `origin/main=ab894c510d54723135c2ac72e226e7552649cf55`。下文路径均相对该仓库根。未修改产品代码、测试、规划、规格、账目或 git 状态；唯一写入为本报告。未读 `examples/wechat-bot/.wechat-config/data`（该目录被 `examples/wechat-bot/.gitignore:101` 忽略，无已跟踪文件）。
inputs: 先读 `round-1.md` 至 `round-5.md`、`round-7.md`、`round-8.md`、`main-thread-round-3.md`，逐条核对 round-8 的 7 项；再读顶层 proposal/design/tasks/ORCHESTRATION/orchestration delta、01/02/03 三域 proposal/design/tasks/全部 spec delta/closure/derived、`acceptance/claims.tsv`、W0 红日志 `T1.log`/`T3.log` 与工作树预置锚。源码与门禁核对覆盖 `assembly/host_document_test.go`、`examples/wechat-bot/{go.mod,tagent.yaml,*_test.go,.gitignore}`、`.gitignore`、`.github/workflows/ci.yml`、`scripts/gates/{lint.sh,check_spec_hygiene.py,check_doc_budget.py,preflight.sh}`、`scripts/comment_policy/main.go`、`golden/runtime/spec_hygiene.json`、`scripts/gates/doc_budget.json`、`docs/comment-gate-tooling.md`、`openspec/specs/**` 中被 delta 触及的主 spec，以及技能脚本 `verify.py`。round-8 七项核对结论：M1 闭合，五处一致。`changes/01-config-surface/tasks.md:3` 写“已预置 `TestDeployedYamlDecodesAfterKeyRemoval`（当前红因 `tagent.yaml:109` 的 `replay_window:` 活键）”且 `-run` 过滤含该名；`ORCHESTRATION.md:95` 预置锚表该文件行补列；`changes/01-config-surface/design.md:26` 补列；`changes/01-config-surface/acceptance/closure.tsv:2` 的 e2e 锚与 `acceptance/claims.tsv:6` 的 C5 anchors 均含该名。当前红因属实：锚定义于 `assembly/host_document_test.go:208`（基线零命中），先以五个“键名加冒号”字面查部署 yaml，全文件唯一命中 `:109`；imports 含 `strings`、`os`、`context`。工作树独有测试函数 10 个/7 文件，与预置锚表七行逐一对应，预置锚所在文件均列入归属叶触碰集。L1 闭合：`changes/03-gates-and-specs/design.md:51-52` 的节类型与 11 份 delta 实际节类型逐一相同（`storm-fuse` REMOVED+MODIFIED、`session-checkpoint-material` MODIFIED+ADDED、`log-archival` REMOVED+MODIFIED+ADDED，其余八份一致）。L2 闭合：03.303 改为 4 处且清单无 task-skeleton-compression；以门 RULES 实扫 11 份 delta 的 ADDED/MODIFIED 正文并对照 `text_sha256`，非 grandfathered 命中恰 4 处（`plugin-mounting/spec.md:5`、`storm-fuse/spec.md:13`、`hot-log-bounds/spec.md:58`、`specs/orchestration/spec.md:5`）。L3 闭合：`changes/03-gates-and-specs/specs/task-skeleton-compression/spec.md:30-40` 恢复「老带段并入同一综述」「被折原文仍可召回」，「中带段的过程细节不并入综述」在场；该 Requirement 6 条 Scenario 与主 spec 同数，差异只余预算改写与语序，「压缩窗口由三字段界定」2 对 2。L4 闭合：`changes/02-checkpoint-retention/specs/session-checkpoint-material/spec.md:43` 与 `changes/01-config-surface/specs/config-hot-reload/spec.md:86` 均已去叶号与“新增”叙述；delta 正文与 Scenario 的叶号命中只剩 `log-archival` 四个既有 Requirement 标题（须逐字对应主 spec）；同类残余见 L1。L5 闭合：11 份 delta 无相对 markdown 链接，`specs/orchestration/spec.md:27` 为反引号文件名。L6 闭合但覆盖面有限（见 L2）：01.101 验证含 `(cd examples/wechat-bot && go build ./... && go vet ./...)`。其余核对：33 个 Requirement 标题在主 spec 的出现次数 ADDED 11 个均 0、MODIFIED 14 个与 REMOVED 8 个均 1；主 spec 34 行键名或常量名命中全部落在 MODIFIED/REMOVED 覆盖块或 `config-hot-reload` Purpose（03.303 已列）；14 个 MODIFIED 块的 Scenario 集与主 spec 对照无重复标题，被删 Scenario 均为预算或旧门语义；03.303 α⁻ 当前树 33 文件（`openspec/specs` 34 行、`docs` 31 行、`examples/wechat-bot` 20 行、`spec_hygiene.json` 1 行）全部落在 03.303 或 01.101 写面，其他进行中变更零命中；03.302 α⁻ 12 文件、01.101 α⁻ 16 文件均在本叶或前置叶写面；26 个“新增”锚全树零定义；`check_spec_hygiene.py` 当前 8 error 与 03.303 所列逐一相同；W0 红日志 T1 三次命中 `:141`、T3 三次命中 `:210`，均为行为 FAIL；四主规格与 `doc_budget.json` 对基线快照相同。round-8 落盘后仅九个规划文件被改（ORCH、一级 delta、01 tasks 与 design、03 tasks 与 design、task-skeleton delta、session-checkpoint-material delta、config-hot-reload delta），改动面与七项修复一一对应，未发现新的重复定义；新增一项阻断见 H1。
not-given: 未提供 W1–W4 实施 diff、绿日志或最终归档态；按禁令未运行 go test/build/长测、网络或上传，不对实施结果作运行认证。`go vet` 是否编译 `smoke` 标签文件未以 `go list` 实测，结论取自 Go 构建约束语义与各文件首行的 `//go:build smoke`。`comment_policy` 与 `gofmt` 的当前树状态未实测（需运行 go 工具链）。H1 的净增行数按块替换模拟得出，未计归档器空行规范化与 Purpose 改写；外来未跟踪目录的来历与处置权限未知。`openspec validate --all --strict` 中失败的 `change/post-training-data-loop` 不属本变更，未分析。`acceptance/verification/history/` 中的旧轮次只作取舍证据，未复审。
commands:
- `git rev-parse --short HEAD; git rev-parse --short origin/main`，两者均为 ab894c51 exit=0
- `git status --porcelain | wc -l`，本报告落盘前为 53；变更目录整体为未跟踪项 exit=0
- `git diff --name-status ab894c51 -- api assembly runtime memory scripts/gates golden .github tests examples/contract examples/wechat-bot/tagent.yaml examples/wechat-bot/tagent.rl.yaml examples/wechat-bot/cmd`，产品源码零 diff，仅五个测试文件与 `scripts/gates/doc_budget.json` exit=0
- `git grep -n TestDeployedYamlDecodesAfterKeyRemoval ab894c51 -- '*.go'`，零命中 exit=1
- `grep -rn TestDeployedYamlDecodesAfterKeyRemoval --include='*.go'`，仅 `assembly/host_document_test.go:205,208` exit=0
- `grep -n -E 'replay_window:|summary_budget_bytes:|hot_log_max_bytes:|archive_max_age:|long_context_tokens:' examples/wechat-bot/tagent.yaml`，仅 `:109` 命中 exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh review openspec/changes/checkpoint-driven-retention` exit=0
- `bash` 同脚本 `closure` 于 `changes/01-config-surface`、`changes/02-checkpoint-retention`、`changes/03-gates-and-specs`，各自 exit=0
- `bash` 同脚本 `claims openspec/changes/checkpoint-driven-retention s5` exit=0
- `bash` 同脚本 `verify openspec/changes/checkpoint-driven-retention s5`（本报告落盘前，r1 至 r5、r7、r8） exit=0
- `openspec validate checkpoint-driven-retention --strict --no-interactive` exit=0
- `openspec validate --all --strict --no-interactive`，167 通过、1 失败（`change/post-training-data-loop`，非本变更） exit=1
- `PYTHONDONTWRITEBYTECODE=1 python3 scripts/gates/check_spec_hygiene.py`，8 error，违例行 `code-documentation/spec.md:439,441`、`config-hot-reload/spec.md:257`、`orchestration/spec.md:927,913`、`request-budget-accounting/spec.md:21,24,28` exit=1
- `python3` 以该门 RULES 扫描 11 份 delta 的 ADDED/MODIFIED 正文并对照 `text_sha256`，非 grandfathered 命中 4 处，同时枚举各 delta 节类型 exit=0
- `python3` 逐条核对 33 个 Requirement 标题在主 spec 的出现次数，并把这 34 行键名命中映射到所属块 exit=0
- `python3` 对照 14 个 MODIFIED 块的 Scenario 集，重复标题 0 exit=0
- `diff` 于 `task-skeleton-compression` 与 `compression-pipeline` 的 delta 块对主 spec 同名块，有差异 exit=1
- `grep -n -E` 叶号于 11 份 delta，仅 `log-archival` 四个标题行命中 exit=0
- `grep -n '新增'` 于 11 份 delta，Scenario 括注命中为 `hot-log-bounds/spec.md:63,68,73` exit=0
- `grep -n -E` 同类括注于 `openspec/specs/*/spec.md`，零命中 exit=1
- `grep -n -o -E` 相对 markdown 链接于 11 份 delta，零命中 exit=1
- `git grep -n -E` 以 03.303 α⁻ 原 pattern 与排除面扫当前树，33 文件，按区域归类后全部在 03.303 或 01.101 写面 exit=0
- `git grep -l -E` 同 pattern 于 `openspec/changes`（排除归档与本变更），零命中 exit=1
- `git grep -l -E` 以 03.302 α⁻ 原 pattern 与排除面扫当前树，12 文件，全在 03.301/03.302 写面或待删 exit=0
- `git grep -l -w -E` 以 01.101 α⁻ 原 pattern 扫非测试 Go 源，16 文件，全在 01.101 写面 exit=0
- `git grep -n -E` 以 01.101 example 残留 grep 扫 `examples/wechat-bot`，19 行/11 文件 exit=0
- `git diff ab894c51 -- '*_test.go'` 取新增测试函数，加 `git ls-files --others --exclude-standard` 的未跟踪测试，共 10 个函数/7 文件，与预置锚表七行逐一对应 exit=0
- `grep -c "func NAME("` 逐名循环 26 个“新增”锚，全部零定义 exit=0
- `grep -n -E 'FAIL|symptom_anchor_test.go:(141|210)'` 于 `acceptance/red/T1.log`、`T3.log`，各三处，均为行为 FAIL exit=0
- `grep -n -i wechat` 于 `.github/workflows/ci.yml` 与 `scripts/gates/lint.sh`，ci.yml:94-106,194-196,562 与 lint.sh:75,82 exit=0
- `grep -n -E '^//go:build' examples/wechat-bot/*_test.go`，含已删键字面的 8 个测试文件中 7 个首行为 `//go:build smoke` exit=0
- `PYTHONDONTWRITEBYTECODE=1 python3 scripts/gates/check_doc_budget.py`，实测 269 篇/48657 行对基线 243/23572，slack 为负 26 篇与 25085 行 exit=1
- `python3` 以该门 `scan` 按已跟踪与未跟踪拆分：已跟踪 243 篇/23572 行恰等于基线，未跟踪 26 篇/25085 行全在 `examples/wechat-bot/skills/interview/agent-interview-helper/` exit=0
- `git check-ignore -v examples/wechat-bot/skills/interview/agent-interview-helper/README.md`，命中 `examples/wechat-bot/.gitignore:88:!skills/interview/**` exit=0
- `python3` 读 `scripts/gates/doc_budget.json` 与 `git show ab894c51:` 同文件：工作树基线 243/23572、`raises` 5 条，authority 均为用户授权或归档指令；基线 243/23418、`raises` 4 条 exit=0
- `python3` 按块替换模拟 delta 转正后的主 spec 行数变化：域级合计约加 82 行，一级 delta 加 59 行 exit=0
- `grep -n -E 'check_doc_budget|only' scripts/gates/lint.sh`，该门在 policy 块（`:86-100`）无条件运行 exit=0
- `grep -n -o -E 'gofmt|comment_policy|lint.sh'` 于四份 tasks 与 ORCH，Go 叶零命中，`lint.sh` 只在 03 tasks 的 `:4`（`bash -n`）与 `:5`、顶层 tasks 的 `:64` exit=0
- `grep -n -c doc_budget` 于 ORCH、03 tasks、顶层 tasks 与 design：ORCH 与 03 tasks 零命中 exit=0
- `diff -q` 四主规格与 `doc_budget.json` 对 `acceptance/baseline/` 快照，均相同 exit=0
- `ls openspec/changes/checkpoint-driven-retention/acceptance/verification/round-9.md`，落盘前不存在 exit=1

findings:
* **High — 文档体量棘轮门在当前工作树已红且已跟踪面零余量，03.303 的 `lint.sh`、F2 与 F4 的 `check_doc_budget.py` 按现规划不可达。** 证据一（环境）：`check_doc_budget.py` 实测 269 篇/48657 行对基线 243/23572，超出全部来自外来未跟踪目录 `examples/wechat-bot/skills/interview/agent-interview-helper/` 的 26 篇 `.md`（25085 行，mtime 为 2026-07）。根 `.gitignore:88` 列了该目录，但 `examples/wechat-bot/.gitignore:88` 的 `!skills/interview/**` 把它重新纳入（`git check-ignore -v` 实证），故进入该门“已跟踪加未忽略未跟踪”的口径；该门 docstring 自述这种口径差会造成本地判红而 CI 判绿。证据二（零余量）：已跟踪面实测 243/23572 恰等于基线。证据三（必然增长）：按块替换模拟，域级 delta 转正净增主 spec 约 82 行（`session-checkpoint-material` 加 121、`config-hot-reload` 加 24 等），一级 delta 另加 59 行；03.303 还要写 CHANGELOG、OPERATION 与回退文档。证据四（次序与触碰集）：该门经 `scripts/gates/lint.sh:93-96` 在 policy 块无条件运行；`changes/03-gates-and-specs/tasks.md:5` 的验证链含 `bash scripts/gates/lint.sh`，顶层 `tasks.md:64` 的 F2 含 `lint.sh` 与 `check_doc_budget.py`，`tasks.md:66` 的 F4 含 `check_doc_budget.py` 且把“`doc_budget.json` 走 `raises`”排在 F4；`ORCHESTRATION.md:24` 的 03.303 触碰集不含 `scripts/gates/doc_budget.json`；`design.md:44` D4 自述“合法增长走 `raises` 具名登记”，而 `doc_budget.json` 现有 5 条 `raises` 的 authority 均为用户授权或归档指令。后果：外来面按 `ORCHESTRATION.md:31` 不得触碰，03.303 的子代理在该门红时无权修复，只能停手上报，W4 最后一叶与 F2 不可达；即使外来目录不计入，零余量加净增也使 03.303 的 `lint.sh` 必红，而上调晚于首次咬合点。与 round-5 H2（hygiene 门当前树已红）同类，round-1 至 round-8 均未实跑该门。建议：由用户裁定外来目录的处置（修 ignore 规则使其不进入该门口径、移出工作树，或明示在不含该目录的检出上执行 F2 与 F4 门）并记入 ORCH；把 `doc_budget.json` 的具名上调（附 `raises` 条目与用户授权）前移到 03.303 执行 `lint.sh` 之前，或把 03.303 与 F2 的该门改记为“上调后复跑”，并把该文件列入执行者的触碰集；不得以删权威文档以外的散文对冲（`doc_budget.json` 的 note 已否该路径）。
* **Low — round-8 L5 同类残余：`hot-log-bounds` delta 三条 Scenario 括注“新增”，原字节搬运后永久进入主 spec。** `changes/02-checkpoint-retention/specs/hot-log-bounds/spec.md:63,68,73`（“`TestArchiveRootEqualToPathIsRefused`，新增”等）；主 spec 163 篇中同类括注零命中。“新增”属变更期叙述，任务行与 design 标注即可，规格文本不应携带；hygiene 门不扫 Scenario，无门覆盖。建议：三处删去“，新增”，只留锚名。
* **Low — L6 修复按 round-8 建议落定，但对 8 个被改写测试文件中的 7 个零覆盖。** `changes/01-config-surface/tasks.md:3` 的 `(cd examples/wechat-bot && go build ./... && go vet ./...)`：`go build` 不编译测试；`go vet ./...` 只按当前构建标签编译，而 `smoke_{bench,data,harness,mcp,recall,skill,test}_test.go` 七个文件首行均为 `//go:build smoke`，被排除；仅 `config_watch_test.go:32` 落在覆盖内，且其改动是 YAML 字符串字面，编译面本无风险。七个 smoke 文件的运行期正确性（夹具现按 `context_window` 等于二倍旧回放窗的约定写，折叠分母改后阈值语义变化）在本变更任何叶与 F2 均不执行：CI 只在 `event-semantics-symptoms` 作业以 `-tags smoke` 编译并只跑 `^TestLocalSmokeSymptom`，其余 smoke 测试只经 `scripts/gates/preflight.sh:88` 本地运行。建议：01.101 验证追加 `(cd examples/wechat-bot && go vet -tags smoke ./...)`（只编译不执行），并在任务行写明 smoke 夹具的运行期验证由 CI 症状锚与 preflight 承担。
* **Low — 全树 lint 的首个执行点是一个不改产品代码的文档叶。** W1 至 W3 各 Go 叶的验证面只有 go build、vet、test 与残留 grep，无 `gofmt -l`、无 `comment_policy`；`bash scripts/gates/lint.sh` 首次出现在 `changes/03-gates-and-specs/tasks.md:5`（03.303，`ORCHESTRATION.md:24` 触碰集无 Go 文件，03 `proposal.md:10` 禁止改产品代码）与顶层 `tasks.md:64`（F2）。`comment_policy` 为棘轮（`docs/comment-gate-tooling.md:58`：计数高于基线即非零退出），W1 至 W3 新增的 Go 注释与格式若越线，在 03.303 才暴露且该叶无权修复。建议：每个写 Go 的叶验证链追加 `gofmt -l` 与 `go run ./scripts/comment_policy`，或在 W3 末叶与 03.303 之间安排一次全量 `lint.sh`。
* **Low — ORCH 台账 S5 行未随 round-8 更新。** `ORCHESTRATION.md:80` 仍记“round-7 verdict 阻断，High 1/Medium 3/Low 4 已按裁定回写规划”；该文件在 round-8 落盘后被修改，但未记 round-8（Medium 1/Low 6）。一级 spec 规定当前轮次状态只记在台账。建议：改记最近轮次与本轮结论。
* **Low — 03.303 任务行仍写“新增 MODIFIED deltas”，三份 delta 已在工作树存在。** `changes/03-gates-and-specs/tasks.md:5`；`changes/01-config-surface/specs/config-hot-reload/spec.md:88`、`changes/03-gates-and-specs/specs/compression-pipeline/spec.md` 与 `task-skeleton-compression/spec.md` 均已含对应块，`design.md:56` 也以名词清单列出。按字面“新增”可能与既有块重复定义。建议：改为“转正已在场的三份 MODIFIED delta”。

frontier: H1——用户裁定外来未跟踪目录的处置，并把 `doc_budget.json` 具名上调前移到 03.303 的 `lint.sh` 之前（或改记该门的次序）且列入触碰集，修订后复审；L1 至 L5 随规划修订，不单独阻断。

verdict: 阻断
