# 公开基准（`internal/bench`）

本目录提供 tagent 的零凭据公开微基准，全部通过 `assembly` 组合根公共入口与进程内脚本化 mock 模型驱动（不访问外部端点，不需要任何 API 密钥），覆盖三类读数：

- **吞吐**：`BenchmarkAssemble`（静态装配）、`BenchmarkAssembleInvoke`（装配 + 单轮）、`BenchmarkInvokeTurn`（常驻 `Run` 独立 session 单轮）、`BenchmarkInvokeParallel`（多并发调用方共享单个 `Run`）。
- **恢复时延**：`BenchmarkRestoreLatency`（在持久化单层 `FactStore` 根目录上重启装配并读回已提交事实，覆盖 0 / 1 / 64 / 256 个已提交会话）。
- **常驻内存与共享会话趋势**：`BenchmarkResidentMemory`（长跑堆占用与每轮分配）与 `BenchmarkInvokeSharedSession`（共享会话转录增长趋势项，不作为吞吐基线）。

读数仅用于同机横向对比代码改动，不构成跨机器 SLO。

## 运行命令

```bash
# 冒烟验证（每项跑 1 次，确认套件可编译可运行）
go test -run '^$' -bench . -benchtime=1x ./internal/bench/

# 吞吐基线（5 次取样）
go test -run '^$' -bench '^(BenchmarkAssemble|BenchmarkAssembleInvoke|BenchmarkInvokeTurn|BenchmarkInvokeParallel)$' \
  -benchtime=2s -count=5 ./internal/bench/

# 恢复时延基线（单层 FactStore 重启装配）
go test -run '^$' -bench '^BenchmarkRestoreLatency$' -benchtime=20x -count=5 ./internal/bench/

# 常驻内存基线
go test -run '^$' -bench '^BenchmarkResidentMemory$' -benchtime=2s -count=5 ./internal/bench/

# 共享会话历史成本趋势
go test -run '^$' -bench '^BenchmarkInvokeSharedSession$' -benchtime=1000x -count=3 ./internal/bench/
```

可使用 `python3 scripts/gates/bench_compare.py` 对比两次基准输出，识别吞吐或分配回归。

## 架构边界

`internal/bench` 已在 `golden/runtime/architecture.json` 中显式登记，仅依赖公开入口（`assembly`、`api/*`、`memory/ledger`、`runtime/agent`），不触碰内部未导出状态。验证方式：

```bash
go vet ./internal/bench/
bash scripts/lint.sh --only contracts
```
