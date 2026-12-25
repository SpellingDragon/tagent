# 公开微基准（`internal/bench`）

本目录提供 tagent 的零凭据公开微基准测试，全部经 `assembly` 静态组合根公开入口与进程内确定性 mock 模型驱动（不访问外部网络，无需任何 API Key），覆盖三类性能指标：

- **装配与单轮吞吐**：`BenchmarkAssemble`（静态装配开销）、`BenchmarkAssembleInvoke`（装配 + 单轮调用）、`BenchmarkInvokeTurn`（常驻 `Run` 独立会话单轮延迟与分配）、`BenchmarkInvokeParallel`（多并发调用方共享同一 `Run` 吞吐）。
- **冷启动恢复时延**：`BenchmarkRestoreLatency`（在持久化单层 `FactStore` 数据根上冷启动装配并读回已提交事实，覆盖 0 / 1 / 64 / 256 个会话规模）。
- **常驻内存与长会话趋势**：`BenchmarkResidentMemory`（连续多轮后堆内存占用与单轮分配）与 `BenchmarkInvokeSharedSession`（单会话历史增长下的增量扫描与请求组装成本趋势）。

基准读数用于同机改动前后横向对比，不作为跨硬件环境固定阈值。

## 运行命令

```bash
# 冒烟验证（每项执行 1 次，确认基准套件编译与运行正常）
go test -run '^$' -bench . -benchtime=1x ./internal/bench/

# 吞吐与并发基线（5 轮取样）
go test -run '^$' -bench '^(BenchmarkAssemble|BenchmarkAssembleInvoke|BenchmarkInvokeTurn|BenchmarkInvokeParallel)$' \
  -benchtime=2s -count=5 ./internal/bench/

# 单层 FactStore 冷启动恢复时延基线
go test -run '^$' -bench '^BenchmarkRestoreLatency$' -benchtime=20x -count=5 ./internal/bench/

# 常驻内存分配基线
go test -run '^$' -bench '^BenchmarkResidentMemory$' -benchtime=2s -count=5 ./internal/bench/

# 共享会话增量历史趋势
go test -run '^$' -bench '^BenchmarkInvokeSharedSession$' -benchtime=1000x -count=3 ./internal/bench/
```

可使用 `python3 scripts/gates/bench_compare.py` 对比改动前后的两次基准输出，量化吞吐或内存分配变化。

## 架构边界

`internal/bench` 已登记于 `golden/runtime/architecture.json`，仅依赖公开入口（`assembly`、`api/*`、`memory/ledger`、`runtime/agent`），不访问任何包内私有状态：

```bash
go vet ./internal/bench/
bash scripts/lint.sh --only contracts
```
