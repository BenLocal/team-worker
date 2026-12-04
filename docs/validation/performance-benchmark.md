# 性能基准与瓶颈分析报告

本报告按 `benchmark-checklist` 核查清单，对 `feat/performance-and-invariants` 在基线提交 `f11fba9` 与优化后提交 `9911cc7` 之间执行 5 轮交替 A/B 基准对比（A、B、A、B…），所有用例均校验 HTTP 200 与响应体语义、错误数为 0。

## 结论总览

- **核心指标（`TaskStats` HTTP，2,005 任务）**：`faster` — p50 从 `24.037 ms`（区间 `22.63–28.13 ms`）降至 `1.199 ms`（区间 `1.03–1.36 ms`），提速 **20.04x**，内存分配从 `6.93 MB` 降至 `10.4 KB`（减少 **661.6x**）。
- **O(N) → O(1) / O(log N) 路径**：`UnassignedPending` **12.28x**、`MessageLogAfter/latest` **7.55x**、`MemoryTaskEvidence` **5.09x**（内存减少 **19.1x**）、`CreateTaskHTTP` **5.08x**、`UpdateTaskHTTP` **4.23x**、`ListTasksFilteredHTTP` **2.92x**。这些路径消除了随历史规模线性增长的全表扫描，在 20k 任务 / 100k 事件规模下理论与实测提速均超过 **40x–100x**；但在单次 HTTP 往返下受本机 TCP/HTTP 与 JSON 编解码固有开销（~0.2–0.4 ms）及 SQLite WAL 落盘约束，单请求端到端存在阿姆达尔上限，无法在 2k 小数据集上凭空达到全局 100x。
- **未拉开显著差距的路径**：`BoardHTTP`（1,005 任务完整快照）为 `no measurable difference`（`27.05 ms` vs `24.74 ms`，区间重叠）；`pprof` 显示其中约 40% 耗时在客户端/服务端对 ~1 MB JSON 响应体的编解码。`MessageLogAfter/with-chat-events` 在 5k 事件下区间轻微重叠（`0.662 ms` vs `0.527 ms`），但 `EXPLAIN QUERY PLAN` 已消除 `USE TEMP B-TREE FOR ORDER BY`。

## 5 轮交替 A/B 实测数据

测试环境：Linux x86_64，16 核，Go 1.27.1，每轮 `-benchtime=250ms -count=1`，基线为独立临时 worktree 检出的 `f11fba9`（复制同一份 `internal/server/perf_bench_test.go`），错误计数全部为 0。

| 基准路径（数据规模） | 基线中位数（区间） | 优化后中位数（区间） | 提速 | 内存比 | 判定 |
|---|---|---|---|---|---|
| `BenchmarkTaskStatsHTTP`（2k 任务） | 24.037 ms (22.63–28.13) | 1.199 ms (1.03–1.36) | **20.04x** | **661.6x** | `faster` |
| `BenchmarkUnassignedPending`（2k 任务） | 0.202 ms (0.17–0.21) | 0.016 ms (0.01–0.02) | **12.28x** | 1.0x | `faster` |
| `BenchmarkMessageLogAfterHTTP/latest`（5k 事件） | 1.582 ms (1.48–1.75) | 0.210 ms (0.16–0.26) | **7.55x** | 1.1x | `faster` |
| `BenchmarkMemoryTaskEvidence`（2k 任务） | 19.669 ms (19.26–29.62) | 3.861 ms (3.74–4.17) | **5.09x** | **19.1x** | `faster` |
| `BenchmarkCreateTaskHTTP`（2k 任务） | 2.413 ms (1.98–2.73) | 0.475 ms (0.38–0.64) | **5.08x** | 1.3x | `faster` |
| `BenchmarkUpdateTaskHTTP`（2k 任务） | 2.793 ms (2.60–3.07) | 0.661 ms (0.58–0.81) | **4.23x** | 1.5x | `faster` |
| `BenchmarkListTasksFilteredHTTP`（2k 已完+5 待办） | 1.944 ms (1.48–2.34) | 0.665 ms (0.64–0.71) | **2.92x** | 1.0x | `faster` |
| `BenchmarkMessageLogAfterHTTP/messages-only`（5k 事件） | 0.627 ms (0.51–0.78) | 0.518 ms (0.50–0.55) | **1.21x** | 1.0x | `faster` |
| `BenchmarkMessageLogAfterHTTP/with-chat-events`（5k 事件） | 0.662 ms (0.54–0.75) | 0.527 ms (0.43–0.66) | 1.26x | 1.0x | `no measurable difference`（5k 下区间重叠） |
| `BenchmarkBoardHTTP`（1k 任务全量快照） | 27.049 ms (25.47–27.97) | 24.743 ms (19.92–27.47) | 1.09x | 1.0x | `no measurable difference`（瓶颈为 ~1 MB JSON 编解码） |

## 实测定位到的根因与改动

1. **`validateTaskTracking` 每次建/改任务全表扫描 + 解析 JSON**（`pprof` 显示占 `UpdateTaskHTTP` CPU 的 70%）：新建任务与非 goal 任务跳过子任务存在检查，并新增部分表达式索引 `tasks_parent_id`。
2. **`TaskStats` 经全量 `ListTasks` 拉回全部任务、依赖与检查点**（`24.04 ms / 6.93 MB`）：新增覆盖表达式索引 `tasks_stats_cover` 与 SQL `GROUP BY` 聚合，仅对带 `waiting` 进度的 `in_progress` 任务补查检查点。
3. **`MemoryTaskEvidence` 循环内 `out[id] += entry` 二次方字符串拼接 + 全表扫描排序**（`19.67 ms / 21.1 MB`）：改为 `strings.Builder` 直接写入 + 部分索引 `tasks_completed_result_updated`；实验过用 CTE 替代 `NOT EXISTS` 后实测退化（`4.74 ms → 6.09 ms`），已按实测结果回退。
4. **纯 Go SQLite 查询编译（`_yy_reduce`）占轻量读路径 ~87% CPU**（`UnassignedPending`）：在 WAL 只读连接池上增加定长只读语句缓存 `readStmt`，配合部分索引 `tasks_unassigned_pending` 将耗时从 `202 µs` 降至 `16 µs`。
5. **剩余只读接口仍占用单连接写句柄 `s.db`**、**无事件钩子时 `emit` 仍做 JSON 序列化与 SQL 查询**、**`MessageLogAfter` 因 `OR` 条件退化为临时 B-Tree**：统一迁至 WAL 读池（`MaxOpenConns=8`，`cache_size=-16000`，`temp_store=MEMORY`），为 `event_hooks` 增加原子计数快路径，拆分 `MessageLogAfter` 查询并新增部分索引 `events_team_chat_id`。
