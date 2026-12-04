# checkpoint-driven-retention 独立语义审查（round 10）

verifier: 独立审查者 ≠实施者；只读

scope: 仅审查 `/Users/pengweiye/Documents/codes/tagent` 的 `openspec/changes/checkpoint-driven-retention` 当前工作树，基线为 `origin/main=ab894c510d54723135c2ac72e226e7552649cf55`，HEAD 同为 `ab894c51`。下文路径均相对该仓库根。未修改产品代码、测试、规划、规格、账目或 git 状态；唯一写入为本报告。未读 `examples/wechat-bot/.wechat-config/data`，未读取外来未跟踪目录的正文，只核对其被门计入的路径与体量。

inputs: 先读 `round-1.md` 至 `round-5.md`、`round-7.md` 至 `round-9.md`、`main-thread-round-3.md`，逐项核对 round-9 六项修复；再读顶层 proposal/design/tasks/ORCHESTRATION/orchestration delta、01/02/03 三域 proposal/design/tasks/全部 spec delta/closure/derived、`acceptance/claims.tsv`、W0 红日志 `T1.log`/`T3.log` 与基线快照。核对结论：H1 的 03.303 文本次序、`doc_budget.json` 触碰集、用户授权停点已写入，但生效字段与执行树仍不闭合；L2 已闭合，01.101 验证含 `go vet -tags smoke ./...`；L3 已加入 `gofmt`/`comment_policy`，但命令不可判定或必红；L4 已更新 round-9 与 doc_budget 待授权，但对修复状态陈述过强；L5 已改为“转正已在场的三份 MODIFIED delta”；L1 只删掉三条 Scenario 括注中的两条。其余核对：11 份 delta 共 ADDED 11、MODIFIED 14、REMOVED 8，标题在主 spec 的出现次数全部符合预期；四主规格与 `doc_budget.json` 对 `acceptance/baseline/` 逐字节相同；W0 两日志仍为具名行为 FAIL。除下列四项外，未发现新的产品接口、生命周期、格式、依赖或触碰集矛盾。

not-given: 未提供 W1–W4 实施 diff、绿日志或最终归档态；按禁令未运行 go test/build/长测、Go vet、gofmt、comment_policy、网络或上传，不对实施结果作运行认证。未提供 `doc_budget.json` 本次上调的用户授权，故只认可规划中的 ◉ 停点，不预设授权。`openspec validate --all --strict` 失败的 `change/post-training-data-loop` 不属本变更，未分析。外来未跟踪目录的来历与处置权限未知。

commands:
- `git rev-parse --short HEAD; git rev-parse --short origin/main; git status --short | wc -l`，均为 ab894c51，工作树条目 53 exit=0
- `git diff --name-status ab894c51 -- api assembly runtime memory scripts/gates golden .github tests/integration/retention examples/wechat-bot/tagent.yaml examples/wechat-bot/tagent.rl.yaml examples/wechat-bot/cmd`，产品侧仅五个测试与 `scripts/gates/doc_budget.json` exit=0
- `PYTHONDONTWRITEBYTECODE=1 bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh review openspec/changes/checkpoint-driven-retention`，全部 PASS exit=0
- 同脚本 `closure` 于 `changes/01-config-surface`，产品叶覆盖 4，全部 PASS exit=0
- 同脚本 `closure` 于 `changes/02-checkpoint-retention`，产品叶覆盖 3、derived 登记 1，全部 PASS exit=0
- 同脚本 `closure` 于 `changes/03-gates-and-specs`，无产品 Go 叶，全部 PASS exit=0
- 同脚本 `claims openspec/changes/checkpoint-driven-retention s5`，C1–C16 全部 pending 并指向在场叶 exit=0
- 同脚本 `verify openspec/changes/checkpoint-driven-retention s5`，r1 至 r5、r7 至 r10 全部 PASS exit=0
- `openspec validate checkpoint-driven-retention --strict --no-interactive`，Change is valid exit=0
- `openspec validate --all --strict --no-interactive`，167 通过、1 失败，失败项为 `change/post-training-data-loop` exit=1
- `PYTHONDONTWRITEBYTECODE=1 python3 scripts/gates/check_spec_hygiene.py`，8 error，位置与 03.303 清单一致 exit=1
- `PYTHONDONTWRITEBYTECODE=1 python3 scripts/gates/check_doc_budget.py`，269 篇/48657 行对基线 243/23572，slack 为负 26 篇/25085 行 exit=1
- `python3` 以该门自身扫描口径拆分已跟踪与未跟踪：已跟踪 243 篇/23572 行，未跟踪 26 篇/25085 行，后者全部位于 `examples/wechat-bot/skills/interview/agent-interview-helper/` exit=0
- `git check-ignore -v examples/wechat-bot/skills/interview/agent-interview-helper/README.md`，命中 `examples/wechat-bot/.gitignore:88:!skills/interview/**`，故进入该门口径 exit=0
- `cmp` 四主规格与 `scripts/gates/doc_budget.json` 对 `acceptance/baseline/` 快照，全部相同 exit=0
- `python3` 解析 11 份 delta 的 Requirement 标题并对照主 spec，ADDED 11、MODIFIED 14、REMOVED 8，无重复或悬空标题 exit=0
- `grep -n "，新增"` 于三域 spec delta，仅 `changes/02-checkpoint-retention/specs/hot-log-bounds/spec.md:63` 一处 exit=0
- 读 `scripts/gates/check_doc_budget.py`、`scripts/gates/doc_budget.json`、`scripts/gates/test_check_doc_budget.py`、`scripts/gates/lint.sh`、`scripts/comment_policy/main.go` 与 `scripts/comment_policy/baseline.json`，核对生效字段、自测与扫描集守卫 exit=0

findings:
* **High — round-9 L3 的修复给 02.204 装了一条无格式判据且必然红的验证链。** `changes/02-checkpoint-retention/tasks.md:7` 以 `gofmt -l assembly runtime memory api tests && go run ./scripts/comment_policy && go test ...` 开头。`gofmt -l` 列出待格式化文件时仍 exit 0，任务没有捕获输出或断言为空；仓库自己的判据是 `scripts/gates/lint.sh:61-66` 的非空输出判红。`go run ./scripts/comment_policy` 不带目录时由 `scripts/comment_policy/main.go:160-163` 默认为单元素扫描集 `.`，而 `scripts/comment_policy/baseline.json:4` 记录的是 `.`、`examples/cli-host`、`examples/wechat-bot`；`main.go:271` 与 `:429-435` 的 `checkScanSet` 会对不等集直接 exit 1，后续 `go test` 永不执行。即使改成带齐目录，02.204 的触碰集只有 `memory/ledger/bootstrap_anchor_test.go` 与 `tests/integration/retention/`，无权修复 W1/W2 写在 `api/config`、`assembly`、`runtime/agent`、`examples/wechat-bot`、`scripts` 的格式或注释回归。后果是 W3 收尾叶按字面不可达，03.x 与 F 链断开。应改为空输出判据或仓库既有 fmt 门，comment_policy 带齐基线扫描集，并把静态门归属到各写 Go 的叶或明确授权的全量修复叶。

* **Medium — 03.303 的 doc_budget 上调没有写出生效字段，“干净检出”也没有绑定到整条 lint 与 F2 的独立检查。** `scripts/gates/check_doc_budget.py:178-188,197-208` 只读 `baseline.files/lines`，`raises` 不参与判红；`:221-229` 的 `--tighten` 还明确拒绝上调。`changes/03-gates-and-specs/tasks.md:5` 却只写“增加具名 `raises` 条目”，未写把 `baseline` 与测量字段改到该副本实测值；一级 `design.md:44` 也把合法增长仅表述为走 `raises`。当前已跟踪面 243 篇/23572 行恰等于基线、零余量，域级 delta 转正与文档同步必然增长，故只追加审计条目后门仍红。执行树同样不闭合：`lint.sh:93-98` 在 policy 块跑 doc_budget，`:104-106` 又跑 `test_check_doc_budget.py`，后者 `:325-332` 断言仓库基线等于现树实测；03.303 只把前一次独立 `check_doc_budget.py` 限定为干净检出，紧接的 `lint.sh` 未限定，仍会在含外来目录的工作树红。F2 的 `tasks.md:64` 把同一句 `lint.sh` 的两个内部门绑到另一棵树，且末尾独立 `python3 scripts/gates/check_doc_budget.py` 未带排除限定；“干净检出”在三处规划文本中没有定义产生方式，若用 HEAD 的 worktree/archive 还会丢掉未提交候选。应明确在同一份含当前候选、排除该外来目录的工作树副本上，先按实测更新 `baseline` 与测量字段、同批追加含 authority 的 `raises`，再跑整条 `lint.sh`；F2 的独立检查与 F4 归档后检查使用同一规则。未授权时保持 ◉ 停点，不得删权威文档对冲。

* **Low — round-9 L1 只删了 2/3：`hot-log-bounds` ADDED 块仍有一处 Scenario 括注“新增”。** `changes/02-checkpoint-retention/specs/hot-log-bounds/spec.md:63` 为 `（TestArchiveRootEqualToPathIsRefused，新增；TestOpenTierRefusesArchiveRootEqualToPath）`；同块 `:68`、`:73` 已无同类括注。该 ADDED 块按一级 `design.md:40` 原字节搬运后进入主 spec，“新增”在主 spec 中没有可指的变更对象。应删去 `，新增`，只留锚名。

* **Low — ORCH 台账 S5 行对 round-9 回写结果的陈述强于事实。** `ORCHESTRATION.md:80` 记“round-9 verdict 阻断，High 1/Low 5 已按裁定回写规划”。事实是 L2、L5 已闭合，L4 的轮次与 doc_budget 待授权已写入；H1 残留生效字段与执行树问题，L1 只闭合 2/3，L3 回写产生上述不可执行命令。doc_budget 待授权与 ◉ 停点本身正确，但“已按裁定回写”不应被读作六项均已闭合。应逐项保留待复审状态，不把回写动作等同修复完成。

frontier: H1——修正 02.204 的 gofmt 空输出判据、comment_policy 扫描集与静态门归属；M1——写明 doc_budget 的生效字段是 `baseline`，并把 03.303 整条 `lint.sh`、F2 独立检查与 F4 归档后检查绑定到同一份含当前候选且排除外来目录的副本；L1、L2 随规划修订，不单独阻断。

verdict: 阻断
