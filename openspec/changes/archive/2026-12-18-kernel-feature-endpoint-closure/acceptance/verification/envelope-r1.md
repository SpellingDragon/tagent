# 审核包络 r1（kernel-feature-endpoint-closure S5 规划收口独立语义审查，由 Ω 冻结）

- changed: openspec/changes/kernel-feature-endpoint-closure/plan.json 及单向编译派生的 38 份多级规格文档与首日直译症状总锚 tests/integration/host/endpoint_closure_symptom_test.go
- invariants:
  - a 用户原话与 S1 四项裁决（五域一次封顶且零版本后缀、剪除 subagent 多轮 continuation 孤岛与 rl 内核录制专口、在 meditation.Module 内闭环启动链上可重放 Reflection 并泛化 Diagnostics 特性字段、清零全部旧特性专属配置节兼容糖与 schema_allowlist 例外并对齐 approval 单作用域与 governance hold 协同建单）逐条有明确承载叶且零静默收窄
  - b 五域十叶的域级与叶级波次依赖图严格单向无环（01 -> 02 -> 04 -> 03 -> 05）且同波次并发工单写面与 `go list -test -deps` 传递编译闭包完全正交（W1 01.101 单路落地单层账本基座；W2 三路 01.102 memory/search+replay、02.201 runtime/checkpoint、02.202 runtime/task/approval 写面与编译闭包两两零交集并发；W3-W8 按真实 Go 构建与契约依赖逐波推进且每波全仓可编译）
  - c 状态主权与异常三态闭合：单层 FactStore 禁止对已封存 history.log 静默截断且 ReadSlice 校验帧摘要，StoreSearcher 双段 SLRU 支持冷 protected 降级淘汰，checkpoint 提交与快照具备原子写围栏且冷启动先 HeadersOnly 读帧头按需读尾部正文，approval 事实与快照统一落 Session(addr) 防逆转复活，Run.Close 有界真排空不紧调无界 Stop()
  - d 架构组件端口 symbols、消费者锚 path#symbol 及派生投影账 derived.tsv 的 evidence_file/invalidated_by/rebuilt_by 全部指向仓内真实非测试生产源码与真实声明符号，forbidden_edges 与 golden/runtime/architecture.json 方向一致
  - e C1-C10 承诺与 5 域 10 叶三锚双向闭合，首日直译症状总锚 tests/integration/host/endpoint_closure_symptom_test.go 不含任何被测模块替身或禁用词、仅调用跨波次签名稳定的公开 API、在基线 main@cdd6306f 真实运行 4 个用例全部跑红（acceptance/red/C10.txt 在档）且非测试生产源码保持 100% 零改动
- exclusions: S6 各叶生产代码改写、各叶实现期红日志 C1..C9 与变异补丁 acceptance/mutations/C1.patch..C10.patch、以及归档 F4
- probe-budget: 5 类只读规划与源码对齐探针（S1 裁决与 ADR 0002-0008 对齐核查、跨包符号引用与同波编译闭包无冲突核查、状态机异常三态与并发围栏核查、机器门禁 review/witness/comments/osmp 复验、首日直译症状总锚真实必红与零生产改动核验）
- stop: 不变量 a-e 全部附带实证凭据与机判 exit 0 记录，frontier 为空
