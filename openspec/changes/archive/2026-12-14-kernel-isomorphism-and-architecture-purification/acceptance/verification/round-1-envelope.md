# 审核包络 r1（S5 阶段规划与首日红证独立审查，派发前冻结）

- changed: 新建多级变更 `openspec/changes/kernel-isomorphism-and-architecture-purification`（`plan.json`、离线签字四视图 `LOGICAL_PLAN.html`、顶层四件套与 `ORCHESTRATION.md`、6 个二级域四件套与 `closure.tsv`/`derived.tsv`、`acceptance/claims.tsv`、`acceptance/comment-scope.txt`、`acceptance/constraint-comments.tsv`、`acceptance/red/C1.txt` 至 `C13.txt`）及 13 个首日必红锚测试文件（非测试生产源码零改动）
- invariants:
  - a 非测试生产源码在 S5 阶段相对于基线 586d3d67 保持零改动，全部门禁（review/witness/comments/closure/claims s5）机判全绿
  - b 单向分层与薄组合根（C1 反向依赖归零与窄结构契约、C2 三子系统自持运行现场消除散装闭包群、C3 代际与 RL 租约下沉后 assembly.Run<=35 字段）直译红锚均走真实生产入口、首日编译通过并死于目标症状，且不抬升 new_max<=59
  - c 插件管线单轨化（C4 Pipeline 消费 p.governors 与新增 PortDeliveryRuling 并删除零消费 ObservationSource、C5 公共 Boot 仅经 WithPlugins 单轨驱动治理/交付/观测且清零旁路与平行观测接口）覆盖全部受影响调用点与契约范例
  - d 亚线性查询与有界向量检索（C6 StoreSearcher 单遍候选读取、锁外 Embed 与有界 LRU 淘汰、C7 FileSegmentStore 纯内存派生事件摘要索引与无关键字 QueryEvents 定点解码）以持久原文为唯一事实源，不引入磁盘第二真相且严守分区授权
  - e 主子 Agent 同构执行与依赖对齐（C8 三份 go.mod 统一锁定 trpc-agent-go v1.11.2-tagent.3、C9 tool/subagent 拔除 trpc runner 双轨使子回合经 runtime/agent 同构享有尾部常驻动态上下文与单轨管线）生产零残留 runner 导入
  - f 持久底座诚实纯化与顶层闭环（C10/C11 建卷与 Rename 全配对父目录 fsync 且物理移除单键 CLI 版 rustviking_kv，同会话在途模型流抢占按追问卡 2 裁定显式登记单独立项；C12 导出接口棘轮下调至 <=78；C13 顶层签字锁定锚零编译期依赖待删符号，确保 S6 原封不动可转绿）
- exclusions: 尚未执行的 S6 生产代码实现、主 specs 转正（F4 执行）及 F 阶段变异补丁文件 `acceptance/mutations/C1.patch` 至 `C13.patch`
- probe-budget: 最多 12 次只读命令或文件读取（批量检查 git status、plan.json、派生四件套、C1–C13 红日志与 13 个首日红锚测试源码，严禁修改仓库任何已存在文件，仅将逐字审查报告写入 `acceptance/verification/round-1.md`）
- stop: 包络 a–f 逐条附实证凭据，真实规划或首日锚缺陷入 frontier，包络外实施建议入 observations，无阻断缺陷则 frontier 填 空 且 verdict 填 放行
