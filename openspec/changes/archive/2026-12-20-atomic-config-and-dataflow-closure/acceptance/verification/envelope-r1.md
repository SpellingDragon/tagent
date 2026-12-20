# 审核包络 r1（atomic-config-and-dataflow-closure S5 规划收口独立语义审查，由 Ω 冻结）

- changed: openspec/changes/atomic-config-and-dataflow-closure/plan.json 及单向编译派生的多级规格文档与首日直译症状总锚 tests/integration/host/atomic_dataflow_symptom_test.go（含首日红日志 acceptance/red/C10.txt）
- invariants:
  - a 用户原话与 S1 全部边界裁决（1=A 统一受围栏提交通道与单调世代盐检查点根除 ABA 复活及 RotateToHistory 门槛归档；2=A StoreSearcher >=2*maxEntries Ghost 窗口抗锁步自踩踏与 HeadersOnly/ReadSlice CRC32C 完整校验及独立拷贝；3=B 所有配置数据项全可选“指定即用、未指定不用”并由 //go:embed 提供内建固定备用模板、加载期唯一 baseDir 单次规范化、清理 9 项冗余/幽灵键并统一 read_file 至 tool/file 多根沙箱；优雅版 4 以 {Allow < Hold < Deny} 三值全序格 ComposePre + 执行核 Loop 单点经会话级 ApprovalBook 结算单工具待审与批量风暴熔断并纯化 api/plugin 三挂点新增双模块共享 ModelObserver；全配置面各场景流程与无自证门禁封口）逐条有明确承载叶且零静默收窄
  - b 五域十叶的域级与叶级波次依赖图严格单向无环且三方印证（W1: 01.101 ∥ 02.201；W2: 01.102 ∥ 02.202；W3: 03.301；W4: 03.302；W5: 04.401；W6: 04.402；W7: 05.501；W8: 05.502），W1 与 W2 同波并发工单写面与 `go list -test -deps` 传递编译闭包两两零交集，跨波次破坏性符号删除与测试/契约样例迁移均落入对应叶 touches 白名单且 f_gates.allowed_roots 100% 覆盖
  - c 状态主权与异常后置三态闭合：acceptance/closure.tsv 全部产品叶（post_disk / post_memory / post_retry）与 derived.tsv 5 条派生结构唯一真源重建关系闭合，Run.Close 先校验 CloseRequest、先有界排空子任务再对 Framework 与全部脏/恢复活跃 Scope 拍取停机检查点，子 Agent 共享 MCP 包覆 noCloseToolSet 借用不误关宿主连接
  - d 架构组件在盘符号与消费者锚（anchors.consumer、closure.tsv entry_file#entry_symbol、derived.tsv evidence_file#invalidated_by/rebuilt_by）全部指向仓内真实非测试生产源码与真实声明符号（新增端口符号与承载叶 goal 一致），forbidden_edges 与 golden/runtime/architecture.json 方向一致或已由 05.501 显式收口
  - e C1-C10 承诺与 5 域 10 叶三锚双向闭合，review/witness/comments/claims s5/wave/osmp step 机器门禁全部 exit=0，首日直译症状总锚 tests/integration/host/atomic_dataflow_symptom_test.go 零被测模块替身（mock/stub/fake/monkeypatch 命中为 0）、零未登记规范约束词注释、仅调用跨波次签名稳定公开契约、在基线 main@8588185c 真实运行 5 个用例全部跑红（与在档 acceptance/red/C10.txt 一致）且已跟踪非测试生产源码保持 100% 零改动
- exclusions: S6 各叶生产代码改写、各叶实现期红日志 C1..C9 与变异补丁 acceptance/mutations/C1.patch..C10.patch、安全禁区 examples/wechat-bot/.wechat-config/data（全程严禁访问）、以及法定停点 osmp sign 与归档 F4
- probe-budget: 5 类只读规划与源码对齐探针（S1 裁决与 18 项断路/9 项冗余承载核查、跨波次编译闭包与全仓破坏性符号级联引用核查、状态机异常三态与生命周期闭环核查、机器门禁 review/witness/comments/claims s5/wave/osmp status 复验、首日直译症状总锚真实必红与零生产改动核验）
- stop: 不变量 a-e 全部附带实证凭据与机判 exit 码记录，阻塞缺陷与非阻塞观察清晰分流，达到 frontier 为空后方可呈交人类签字停点
