# 审核包络 r2（kernel-nirvana-and-uniform-contracts S5 规划收口独立语义复审，由 Ω 冻结）

- changed: openspec/changes/kernel-nirvana-and-uniform-contracts/plan.json（修复 round-1 检出的 F1-F4 阻塞项与 O1-O2 观察项）及重编生成的 44 份多级规格文档与首日直译症状总锚 assembly/nirvana_coherence_anchor_test.go
- invariants:
  - a 用户原话 S1-S4 逐条承载无静默裁剪，且 f_gates.allowed_roots 已对齐全量合法受控根前缀（关闭 F4）
  - b 四大统一度量衡契约与 Go 编译传递闭包自底向上严密闭合：02.201(api/*) → 03.301(memory/ledger+memory 根文件) → 03.302(memory/*) → 02.202(解耦 runtime/* 的通用 runtime/checkpoint) → 04.401(统合擦净 runtime/{state,task,task/approval,agent} 全包) → 04.402(解除 tool/recall/get_public_test.go 对 assembly 的反向测试导入)，消除跨波次编译死锁与同包写面断档（关闭 F1）
  - c 单层 FactStore 完整保全 6 项生产角色零不可逆有损，且 01.102 明确平移 fileFixer 文件事实为纯净静态类型、05.503 明确锚点测试不触发 BuildBridge 子进程宿主构建（处置 O1/O2）
  - d 域 03 与域 05 的域级 depends_on 已收敛至精确前置叶（02.201 与 04.401），logical_view.ready_work_orders 在 Wave 8 实测同时吐出 04.402、05.501、05.502、05.503 四张写面与未冻结编译传递闭包均互不相交的并发工单，与顶层编排规格 100% 一致（关闭 F2）
  - e C1-C14 全部指向磁盘真实存在的域级 spec.md 且双向包含 [Cn] 标记（C14 已并入域 06 thin-static-assembly spec，关闭 F3），首日直译症状总锚 assembly/nirvana_coherence_anchor_test.go 零被测模块 mock、基线真实运行必红且非测试生产源码保持零改动
- exclusions: S6 各叶生产代码改写、各叶实现期变异补丁 acceptance/mutations/C1.patch..C14.patch 与归档转正 F4
- probe-budget: 5 类只读复审探针（round-1 F1-F4 根因关闭复核、go list 全波次 Go 编译传递闭包对账、logical_view.ready_work_orders 波次排期复跑、claims.tsv 14 条 spec 物理文件双向闭合核对、首日红锚与零生产改动复验）
- stop: 不变量 a-e 全部附带实证凭据与机判 exit 0 记录，round-1 F1-F4 根因全部关闭且 frontier 为空
