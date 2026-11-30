# round-12 独立验证报告

verifier: 独立审查者 ≠实施者；只读
scope: 仅复审 checkpoint-driven-retention 的 round-12 审核包络：Go 格式守卫对正常已格式化、已删除、未格式化三类输入不假绿，以及 comment_policy 扫描集保持 .、examples/cli-host、examples/wechat-bot；doc_budget、Scenario、台账只作机器回归。
inputs: /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention/proposal.md、design.md、tasks.md、specs/**、acceptance/claims.tsv；三域 proposal/design/tasks/specs/closure/derived；ORCHESTRATION.md 的 round-12 审核包络与 Go 静态门守卫；scripts/comment_policy/main.go 与 baseline.json；origin/main=ab894c51 与当前工作树。
not-given: 未提供 W1–W4 实施 diff、绿日志、最终归档态或 doc_budget 上调授权；按禁令未运行 go test、go build、长测、网络、上传或安装依赖，未复审产品行为，未将历史 verification 报告或上一轮问询作为复审输入。
commands:
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh review /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh closure /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention/changes/01-config-surface` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh closure /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention/changes/02-checkpoint-retention` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh closure /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention/changes/03-gates-and-specs` exit=0
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh claims /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention s5` exit=0
- `openspec validate checkpoint-driven-retention --strict --no-interactive` exit=0
- comment_policy 扫描集静态断言：ORCH 参数与 baseline.dirs 均为 .、examples/cli-host、examples/wechat-bot，counts 为空 exit=0
- /tmp/checkpoint-driven-retention-grill-r12 正常已格式化探针：files=formatted.go，out 空，guard exit=0
- /tmp/checkpoint-driven-retention-grill-r12 已删除探针：git diff --diff-filter=ACM 与未跟踪枚举均无该路径，files 空，out 空，guard exit=0
- /tmp/checkpoint-driven-retention-grill-r12 未格式化探针：files=unformatted.go，out=unformatted.go，guard exit=1
- `bash /Users/pengweiye/.qoder/skills/openspec-multilevel-planning/scripts/validate.sh verify /Users/pengweiye/Documents/codes/tagent/openspec/changes/checkpoint-driven-retention s5` exit=0
audit-envelope: changed=ORCHESTRATION.md 的 Go 格式守卫与 S5 台账;invariants=删除项排除、命令替换与 xargs 非零传播、gofmt -l 空输出、comment_policy 三目录扫描集、守卫归属写 Go 叶;exclusions=产品行为、运行测试、外来目录、doc_budget 授权、其余已通过项;probe-budget=3/3;stop=三类代表探针完成后停止，未扩测。
frontier: r12 N1——files 命令替换及收集管道失败未传播到守卫最终退出码，违反“命令替换非零必须使守卫失败”。
observations: O1——doc_budget 上调授权仍未见，按显式排除不重审，03.303 的 ◉ 停点保留；O2——工作树存在本变更外的前置归档、主 spec 与外来未跟踪差异，按显式排除不纳入 frontier。
convergence: envelope-covered=yes;prior-root-causes=open;frontier=open;observations=disposed
verdict: 不放行

findings:
r12 N1 blocker：不变量“命令替换非零必须使守卫失败” → 证据：ORCHESTRATION.md:30 的 `files=$(...)` 与后续 `out=$(...)` 以分号隔开，files 赋值的非零退出状态被丢弃；其内部 `git diff` 与 `git ls-files` 又位于通往 `sort` 的管道，未启用 pipefail，任一 git 非零都可被 sort 的 0 掩盖。`out=$(...) && test -z "$out"` 只能传播格式化与 xargs 失败，不能补救 files 收集失败 → 处置：阻断放行；须由写 Go 叶将文件收集和格式化两段失败都纳入最终退出码后再复审，本轮不修复。

observations detail:
O1 doc_budget 授权属于明确排除项；当前 ORCHESTRATION.md S5 台账仍记录待用户明示，本报告不代替授权，也不重审预算基线。
O2 当前工作树的既有归档、主 spec 转正、外来未跟踪目录及测试差异均超出 round-12 包络；仅记录其存在，不分析、不修改、不计入 frontier。
