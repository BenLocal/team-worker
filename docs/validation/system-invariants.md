# 系统隐含不变量：形式证明与反例清单

本文系统盘点 `team-worker` 跨越存储、任务状态机、检查点、收件箱、Agent 生命周期、Hub 长轮询、成员记忆和 Web 鉴权的 16 条核心隐含不变量，每条都给出基于源码的形式化证明或可执行反例测试（见 `internal/store/invariants_proof_test.go`、`internal/store/regression_fuzz_test.go`、`internal/store/agent_run_fuzz_test.go`、`internal/memory/bug_property_fuzz_test.go`、`internal/board/bug_property_fuzz_test.go`）。

## 总览

| 编号 | 隐含不变量 | 结论 | 证据 / 处理 |
|---|---|---|---|
| I1 | 新增直接依赖与任务交接（handoff）保持依赖图无环 | **已证明** | 归纳 + 穷举验证 34,752 次加边与 6,516 次交接（`TestExhaustiveHandoffAcyclicityProof`） |
| I2 | 快照恢复保持 `task_deps` 无环 | **边界证明 + 反例** | 未篡改快照由单事务导出故无环；篡改 JSON 可恢复出环（`CE1_RestoreSnapshotAcceptsCyclicTaskDeps`） |
| I3 | Goal 层级（`parentId`）无环且非空 Goal 不可降级 | **已证明（写入路径）** | `validateTaskTracking` 递归 CTE 检环 + 检子任务；同 I2，篡改快照不做重检 |
| I4 | 非 `in_progress` 任务不持有任务锁 | **发现真实缺陷并已修复 + 保留边界反例** | 修复 `StatusBlocked` 未清空 `locked_by` 导致解锁后 `pending` 任务永久锁死（`TestBlockedTransitionReleasesTaskLock`）；另记录空 `Caller` 可进入无锁 `in_progress`（`CE4`） |
| I5 | `status == blocked` 当且仅当 `len(blocked_by) > 0`，且已完成任务无阻塞项 | **反例（3 处）** | 已完成任务可被 `AddBlockedBy` 加依赖（`CE2`）；显式领取可把 `blocked` 改 `in_progress`；无依赖时也可手设 `blocked` |
| I6 | `superseded` 任务不可逆转且不可再修改 | **部分证明 + 反例** | 状态/替身/进度/父子字段不可变；但 `Subject`/`Owner`/`Metadata` 仍可改（`CE3`） |
| I7 | Checkpoint 终态（`completed`/`canceled`）不可逃逸且 `next_at IS NULL` | **已证明** | `UpdateCheckpoint`、`AdvanceCheckpoints`、`cancelTaskCheckpoints` 封闭性 + `FuzzCheckpointStateMachineInvariants` |
| I8 | Checkpoint 超时升级单调且每级至多触发一次（Leader → Operator） | **已证明 + 边界行为** | `advanceCheckpoint` 三分支互斥 + `FuzzCheckpointStateMachineInvariants`；另记录迟到 `ack` 触发 Leader 告警后即使距 `ResultDueAt` 尚远仍会在 `EscalateAfter` 后升级 Operator（`CE6`） |
| I9 | `plan_required=1` 的成员在计划获批前无法开工或完工 | **非空 Caller 已证明 + 空 Caller 反例** | `requireApprovedPlan` 拦截非空 `Caller`；空 `Caller`（如未带身份的 API 调用）会跳过校验（`CE4`） |
| I10 | 启用预算强制后超支禁止新领任务，且告警每轮预算至多发一次 | **已证明（`→ in_progress`）** | `tasks.go` `budgetExhausted` 校验与 `costs.go` `budget_alerted` 单事务置位；不拦截直接 `pending → completed` |
| I11 | 已替换或已停机的 Run ID 无法修改当前运行实例 | **5 条路径已证明 + 2 处空 RunID 反例** | `AgentExitedRun`、`RequestAgentStop`、`SaveSession`、`RecordProtocol`、`PreviousRunID` 严格围栏（`FuzzReplacedAgentRunRejectsLateWrites`）；空 `runID` 在 `SetAgentActivity` 和 `RegisterAgent` 可穿透（`CE5`） |
| I12 | 协议升级通知送达所有运行中成员（含带 `user` 前缀的成员） | **发现真实缺陷并已修复** | `PublishProtocol` 原直接投递给 `a.Name` 遗漏 `user_name + "_" + name` 邮箱；已改为经 `resolveInbox` 解析（`TestPublishProtocolReachesUserScopedMemberInbox`） |
| I13 | 收件箱成功领取不重叠，失败回调按原 ID 归还，幂等键精确重放 | **已证明（UTF-8）+ 边界反例** | `claimInbox` 串行写事务删除 + `FuzzInboxDeliveryOrder` + `FuzzMessageIdempotencyInvariant`；另经 fuzz 发现：Go 层直接传入含非法 UTF-8 字节的 `SendInput.Content` 时，`json.Marshal` 会替换为 `\uFFFD`，导致首次返回原字节、重试返回替换后字符串（HTTP/JSON 入口只接收合法 UTF-8 不受影响） |
| I14 | Hub 长轮询（`Changed()` 先于读库）不漏掉已提交写入 | **已证明** | 见下文线性化证明（`store.write` 先 commit 再 `Hub.Notify`，读前订阅） |
| I15 | 成员个人记忆目录隔离、防路径穿越与 BaseHash 乐观并发（CAS） | **已证明** | 十六进制编码键 + `os.OpenRoot` + 禁符号链接 + 锁内 SHA-256 校验与原子重命名（`FuzzMemoryBaseHashCAS`） |
| I16 | Web 看板鉴权、防跨源与 `?next=` 防开放重定向 | **已证明** | `CrossOriginProtection` + 常量时间哈希比对 + HMAC 签名 Cookie + `localPath` 过滤（`FuzzProtectRedirectAndHeaders`） |

---

## 重点形式化证明

### 1. Hub 长轮询不漏唤醒（I14）

设某次写事务 $W$ 在时刻 $t_{\text{commit}}$ 提交到 SQLite WAL，并在同一串行路径上随后于时刻 $t_{\text{notify}} > t_{\text{commit}}$ 执行 `Hub.Notify()`（在 `h.mu` 内递增 `version`、关闭旧 channel $c_k$、安装新 channel $c_{k+1}$）。

任一长轮询读端（`server.receive`、`server.changes`、`Deliverer.watch`）严格按顺序执行：
1. 在 $t_{\text{sub}}$ 获取 `h.mu`，读出 channel $c_m$；
2. 在 $t_{\text{read}} > t_{\text{sub}}$ 从 WAL 读库；
3. 若未见目标状态，则等待 `<-c_m`。

若写 $W$ 的结果在 $t_{\text{read}}$ 尚不可见，则 $t_{\text{commit}} > t_{\text{read}}$（否则 SQLite WAL 快照已可见 $W$）。由此 $t_{\text{notify}} > t_{\text{commit}} > t_{\text{read}} > t_{\text{sub}}$。由于 `Hub.Notify()` 与 `Hub.Changed()` 通过同一互斥锁 `h.mu` 全序化，发生在 $t_{\text{sub}}$ 之后的 `Notify()` 必然关闭 $c_m$ 或在其之前的某次 `Notify()` 已关闭 $c_m$。因此 `<-c_m` 必定被唤醒，读端绝不会因读与等之间的竞态永久挂起。

### 2. Checkpoint 终态吸收与至多一次升级（I7, I8）

定义状态集合 $S = \{\text{scheduled}, \text{notified}, \text{acknowledged}, \text{completed}, \text{canceled}\}$，终态集 $T = \{\text{completed}, \text{canceled}\}$。
- **终态吸收**：对所有写入口（`UpdateCheckpoint`、`AdvanceCheckpoints`、`cancelTaskCheckpoints`），当 $s \in T$ 时：
  1. `checkpointNextAt` 返回零时间，`saveCheckpoint` 写入 `next_at = NULL`，因此 `WHERE next_at <= ?` 永不选中终态行；
  2. `cancelTaskCheckpoints` 条件为 `status NOT IN ('completed', 'canceled')`；
  3. `UpdateCheckpoint` 对 `completed` 只允许同参幂等完成、对 `canceled` 只允许空操作取消，其余动作均返回 `KindConflict`。
  故 $s \in T$ 不可转移到 $S \setminus \{s\}$。
- **单调升级**：记告警状态元组 $(L, O) \in \{0, 1\}^2$ 表示 `LeaderAlertAt != ""` 与 `OperatorAlertAt != ""`。`advanceCheckpoint` 每次至多将状态按 $(\text{scheduled}, 0, 0) \to (\text{notified}, 0, 0) \to (\cdot, 1, 0) \to (\cdot, 1, 1)$ 或在 `leader == owner || leader == operator` 时直接 $(\cdot, 0, 0) \to (\cdot, 1, 1)$ 推进；一旦 $O = 1$，`checkpointNextAt` 返回零时间（`next_at = NULL`），因此 Leader 与 Operator 告警各至多触发一次。

### 3. 通过不变量分析发现并修复的两处真实缺陷

1. **任务转 `blocked` 未释放锁导致解锁后永久锁死（I4）**：
   - 修复前：`internal/store/tasks.go` 在 `switch *in.Status` 中仅对 `completed`/`pending`/`superseded` 清空 `LockedBy`/`LockedAt`，遗漏了 `blocked`。当 `alice` 领取任务后改为 `blocked` 并挂上前置任务 `B`，`B` 完成后 `resolveDependents` 把任务改回 `pending` 却不释放锁，导致 `bob` 领取该 `pending` 任务时被 409 拒绝。
   - 修复：在 `tasks.go` 状态切换分支加入 `model.StatusBlocked` 清空锁；回归测试 `TestBlockedTransitionReleasesTaskLock` 修复前失败、修复后通过。
2. **`PublishProtocol` 未解析带用户前缀的成员邮箱（I12）**：
   - 修复前：`internal/store/protocol.go` 直接向 `a.Name` 投递协议更新通知，导致 `user != ""` 的成员（邮箱为 `<user>_<name>`）永远收不到协议更新。
   - 修复：投递前通过 `resolveInbox(ctx, tx, a.Team, a.Name, "")` 解析实际邮箱；回归测试 `TestPublishProtocolReachesUserScopedMemberInbox` 修复前失败、修复后通过。
