# 任务依赖的不变量

## 新增直接依赖不会形成环

把同一团队的任务看成有向图。边 `u → v` 表示任务 `u` 被任务 `v` 阻塞。以下证明覆盖 `checkDeps` 对一次新增直接依赖的判断，假设修改前的图无环，新增的边都从同一个任务 `u` 出发。

如果某个新阻塞项 `v` 在旧图中能沿依赖到达 `u`，增加 `u → v` 就会形成环。长度为零的路径包括 `u → u`。

反过来，假设修改后出现了一个环，取其中一条新增边 `u → v`。这个环可以取为简单环，所以从 `v` 回到 `u` 之前不会再次经过 `u`。其余新增边都从 `u` 出发，因此回程只能使用旧边。于是 `v` 在旧图中已经能到达 `u`。

[数据库检查](../../internal/store/tasks.go#L659)从所有拟新增的阻塞项向下遍历，发现任何一项可到达 `u` 就拒绝。检查和新增在同一写事务里执行。空图满足初始条件，删除边也无法形成环，所以只由这两类变更构成的序列保持无环。用独立的拓扑排序对照了 4 个节点上的 543 个有向无环图及 34,752 种新增边集合，结果一致。

## 任务交接（Supersede）同样保持无环

任务交接由 `transferTaskDependents` 在同一写事务中把每条指向旧任务 `u` 的依赖边 `x → u` 改写为 `x → v`（`v = SupersededBy`），并清除所有指向 `u` 的边，因此交接后 `u` 的入度为 0。

假设交接前图 `G` 无环，而交接后的图 `G'` 出现了简单环。该环必然包含至少一条新增边 `x → v`；由于简单环最多经过 `v` 一次，环中至多有一条新增边。环上从 `v` 返回 `x` 的路径无法经过入度为 0 的 `u`，只能完全由旧边组成。将该旧路径与旧边 `x → u` 拼接，即得到旧图 `G` 中从 `v` 到 `u` 的路径（含 `x = v` 时的直接边 `v → u`）。反之，若旧图中 `v` 可到达 `u`，其最后一条边 `x → u` 在交接后变为 `x → v`，立即闭合出环 `v ⇝ x → v`。

因此交接保持无环当且仅当旧图中 `v` 不可达 `u`，这正是 [validateTaskTracking](../../internal/store/task_tracking.go#L51) 调用 `checkDeps(ctx, q, team, t.ID, []string{next.ID})` 校验的充要条件。`TestExhaustiveHandoffAcyclicityProof` 对 4 节点全部 543 个有向无环图 × 12 个有序节点对（共 6,516 次交接迁移）做穷举对照，100% 一致。

## 快照恢复的无环边界与反例

`CreateSnapshot` 在单个写事务里读取 `tasks` 与 `task_deps`，因此未篡改的合法快照恢复后仍无环。但 `RestoreSnapshot` 直接按行插入快照 JSON 中的 `task_deps`，恢复时不做环检测。`TestInvariantCounterexamples/CE1_RestoreSnapshotAcceptsCyclicTaskDeps` 构造了含 `A → B` 与 `B → A` 的快照并成功恢复出环。

## 反例：存在未完成前置任务时仍可领取

用本地临时 daemon 实测。创建任务 B，初始为 `pending`。创建依赖 B 的任务 A，初始为 `blocked`。Leader 执行 `team-worker task update demo <A> --status in_progress` 后，A 持有任务锁并进入 `in_progress`，依赖列表仍包含 B，B 仍为 `pending`。

因此，「存在未完成前置任务就无法领取」在当前实现中不成立。[状态更新](../../internal/store/tasks.go#L192)检查预算与任务锁。显式领取是否应拒绝还有未完成依赖的任务，需要单独确定 API 契约。
