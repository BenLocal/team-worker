# Agent 消息发送、投递与唤醒流程

本文基于当前源码说明 `team-worker` 中每个 Agent（`codex app-server`）处理消息发送、收件箱投递、人工直发、催办与指令同步的完整链路，以及旧后端的会话迁移。

---

## 一、整体链路总览

```mermaid
flowchart LR
    subgraph Outbound["1. 出站写入"]
        CLI["Agent 执行 team-worker inbox send / broadcast"] --> API["server HTTP/Socket API"]
        SYS["Announcer / Checkpoints / Nudger / Feishu"] --> Store
        API --> Store["store.Send (SQLite messages + events)"]
        Store -->|"事务提交后"| Hub["Hub.Notify() 广播"]
    end

    subgraph Delivery["2. 入站分发（daemon 进程内）"]
        Hub --> Deliv["Deliverer (每运行实例 1 goroutine)"]
        Deliv -->|"waiting 或 working+高优消息\n500ms 短合批 -> ReceiveWith(50)"| Mgr["appserver.Manager"]
        Nudge["Nudger (15s 轮询)"] -->|"worker 1m / leader&blocked 10m"| Mgr
        Inst["instructionSync"] -->|"thread/resume 同步指令"| Mgr
    end

    subgraph Runtime["3. Codex app-server 进程"]
        Mgr -->|"activeTurnID != '' -> turn/steer\n空闲或回退 -> turn/start"| Codex["codex app-server (JSON-RPC)"]
        Codex -->|"turn/started, item/*, turn/completed"| State["更新 activeTurnID / activity / action"]
        State -->|"OnActivity -> SetAgentActivity"| Store
        State -->|"只读 WebSocket (live.go) + transcripts.db"| UI["Web 看板实时流 & 历史记录"]
    end
```

---

## 二、四条消息与控制链路详解

### 链路 1：Agent 发消息（出站）

1. Agent 在工具调用中执行 `team-worker inbox send <team> <to> "<text>"`（或 `inbox broadcast`、`lifecycle idle`、`lifecycle request-shutdown`）。
2. CLI 通过本机 Unix socket 调 `POST /v1/teams/{team}/inboxes/{to}`（[internal/cli/inbox.go](../internal/cli/inbox.go) → [internal/server/server.go](../internal/server/server.go)）。
3. `store.Send`（[internal/store/inbox.go](../internal/store/inbox.go#L32-L120)）在单事务内完成：
   - 校验团队、消息类型与可选幂等键（`message_idempotency`）；
   - 将消息写入 `messages` 表，并同时记入只追加的 `events` 表；
   - 事务提交后调用 `OnChange` → `Hub.Notify()`，唤醒所有阻塞在 `Hub.Changed()` 上的监听者（包括 `Deliverer`、`Announcer`、`HookRunner` 以及长轮询请求）。

### 链路 2：收件箱自动投递（`Deliverer`）

源码：[internal/server/deliver.go](../internal/server/deliver.go#L15-L216)。

```mermaid
sequenceDiagram
    participant Store as SQLite Store / Hub
    participant D as Deliverer.watch (per agent)
    participant A as appserver.Instance
    participant C as codex app-server

    Store-->>D: Hub.Changed() 唤醒
    D->>Store: GetAgent(team, name)
    alt activity == blocked
        D-->>D: 直接返回，等离开 blocked 状态
    else 查收件箱
        D->>Store: Peek(team, name)
        alt activity == working 且无高优消息
            D-->>D: 直接返回，等 turn/completed 变 waiting 再投递
        else waiting 或 working+高优消息(shutdown/leader/operator/system)
            alt 仍在 RetryBackoff (5s) 或 CoalesceWindow (500ms) 内
                D-->>D: 返回剩余时长，定时再发
            else 到点且 app-server 存活
                D->>Store: ReceiveWith(limit=50) 取出并删除消息
                D->>A: SendMessage(FormatMessages(msgs))
                alt activeTurnID != ""
                    A->>C: JSON-RPC turn/steer
                    Note over A,C: 若 turn 刚结束则回退 turn/start
                else 空闲
                    A->>C: JSON-RPC turn/start
                end
                alt RPC 失败
                    Store-->>Store: ReceiveWith 按原 id 放回 messages 顶部
                    D-->>D: 退避 RetryBackoff (5s) 后重试
                end
            end
        end
    end
```

关键实现细节：

- **协程模型**：`Deliverer.Sync`（[deliver.go#L97-L124](../internal/server/deliver.go#L97-L124)）为每个 `a.Nudge && a.Backend == model.BackendAppServer` 的运行实例维护一个 `watch` goroutine；实例退出或 `RunID` 变更时取消旧协程。
- **状态与高优直通**（[deliver.go#L160-L216](../internal/server/deliver.go#L160-L216)）：
  - `ActivityBlocked`：等待审批/人工介入时不投递。
  - `ActivityWorking`：若收件箱中含高优消息（`shutdown_request`、来自团队 Leader / `operator` / `"team-worker"` 系统告警），直接走 `SendMessage` → `turn/steer` 实时注入（按 FIFO 顺序带上同批未读消息）；若全是普通平级成员消息，则等本轮结束变为 `waiting` 后再批量投递。
  - 无 `StartupGrace` 盲等，握手就绪且 `Alive(a)` 为真即可投递；离线时 1 秒后重试。
- **短合批与失败退避分离**：
  - `CoalesceWindow = 500ms`：合并瞬间突发到达的多条消息为一次投递，不再按发送者长节流。
  - `RetryBackoff = 5s`：仅在 `SendMessage` 失败时触发退避，与正常合批解耦。
- **至少一次 / 失败保序回滚**：`store.ReceiveWith`（[internal/store/inbox.go#L263-L355](../internal/store/inbox.go#L263-L355)）先在事务内 `DELETE ... RETURNING` 取出消息，在事务外调 `SendMessage`；若 RPC 失败，将消息按原 `id` 放回 `messages` 表头部保序等待下次重试。

### 链路 3：Web 看板只读实时流

源码：[internal/board/live/live.go](../internal/board/live/live.go)。

- 浏览器向 `POST /api/terminal/ticket` 申请一次性 ticket 后建立只读 WebSocket（`GET /api/terminal/ws`），订阅 `appserver.Manager.Subscribe` 推送的结构化对话与状态事件，并配合 `/api/teams/{team}/agents/{name}/transcript` 加载持久化的历史对话（使用 Streamdown 渲染）。
- Web Sessions 面板为纯只读视图，不再提供输入框、发送或中断控制。

### 链路 4：后台催办、任务播报、检查点与指令热同步

- **未指派任务播报（`Announcer`）**（[internal/server/announce.go](../internal/server/announce.go#L38-L121)）：监听 `Hub.Changed()`（兜底 30s），发现新出现的无负责人 `pending` 任务后写入 Leader inbox，由 `Deliverer` 唤醒。
- **检查点到期通知（`runCheckpoints`）**（[internal/server/checkpoints.go](../internal/server/checkpoints.go)）：每秒扫描到期检查点，写入目标成员/Leader/`operator` inbox，由 `Deliverer` 投递。
- **空闲催办（`Nudger`）**（[internal/server/nudge.go](../internal/server/nudge.go#L50-L200)）：
  - 每 `NudgeInterval = 15s` 检查运行中的 `app-server` agent；
  - Worker 若处于 `waiting` 且收件箱为空，但名下仍有未完成且未登记 `waiting` 的执行任务，满 `WorkerStallAfter = 1m` 即发送首次提醒，之后按 `StallRepeat = 30m` 最多提醒 2 次，仍无响应则通知 Leader；
  - Leader 协调检查与 `blocked` 阻塞告警保持 `StallAfter = 10m`。
- **指令热同步（`instructionSync`）**（[internal/server/instsync.go](../internal/server/instsync.go#L55-L156) + [internal/appserver/appserver.go](../internal/appserver/appserver.go#L538-L611)）：
  - 修改团队或成员 Prompt 时重建 `developerInstructions`，空闲时直接 `thread/resume` 生效，进行中则排队在 `turn/completed` 后自动应用。

---

## 三、`app-server` 轮次与状态回流

源码：[internal/appserver/appserver.go](../internal/appserver/appserver.go#L613-L687)、[L1051-L1559](../internal/appserver/appserver.go#L1051-L1559)。

1. **启动与握手**：`Instance.handshake` 执行 `initialize` → `initialized` → `thread/start`（或 `thread/resume`），拿到 `threadID` 后立刻通过 `OnThread` 回调写入 `sessions` 表（`Source: "app-server"`，[runner.go#L384-L392](../internal/runner/runner.go#L384-L392)），再用 `turn/start` 发出初始提示词。
2. **轮次状态流转**：
   - `turn/started` → `setTurnStarted` 置 `activity = working`，推送 WebSocket 状态事件，并通过 `OnActivity` 写库。
   - `item/started` → 更新细粒度 `action`（如命令执行、MCP 调用、文件修改）并推送到看板。
   - `turn/completed` → `setTurnCompleted` 清空 `activeTurnID` 与 `action`，置 `activity = waiting`，如有排队的 `developerInstructions` 则拉起 `applyInstructions`；随后通过 `OnActivity` 写库并触发 `Hub.Notify()`，自动唤醒等待中的 `Deliverer`。
   - Worker 提示词（[internal/spawn/prompt.md](../internal/spawn/prompt.md#L190-L195)）要求无可执行任务时汇报一次 `idle` 后直接结束当前 turn 待命，不再调用 `inbox receive --wait 60` 轮询。

---

## 四、历史 `tmux` / 交互式 CLI 兼容项状态

| 项目 | 当前状态 | 说明 |
| --- | --- | --- |
| `Deliverer` 15s `StartupGrace` 与 30s 按发送者 `Throttle` | **已移除** | 改为 `CoalesceWindow = 500ms` 短合批 + `RetryBackoff = 5s` 失败退避 |
| `Deliverer` 在 `working` 时一刀切阻塞 | **已改造** | 高优消息（`shutdown_request`、Leader、`operator`、`team-worker`）实时走 `turn/steer`，普通平级消息等 turn 结束合批 |
| Worker 提示词 `inbox receive --wait 60` | **已移除** | 改为直接结束 turn 待命，由 `Deliverer` 自动唤醒 |
| `Nudger` 2s 高频轮询与 10m 首次 worker 提醒 | **已调整** | 轮询改为 `15s`；worker 遗漏 open task 首次提醒缩短到 `1m`（重催仍 `30m`，Leader/blocked 保持 `10m`） |
| `team-worker hook` 子命令与 `codex.go` hook 注入 | **已移除** | 删除 `internal/cli/hook.go` 与 `internal/agent/hooks.go` |
| `subprocess` 后端、`lifecycle supervise` 与 `lifecycle on-exit` | **已移除** | app-server 退出直接由进程内 `OnExit` 回调回报；旧库历史记录仍可用于探测、清理进程与续接线程 |
| `captureSession` 扫 `~/.codex/sessions/` 兜底 | **已移除** | 删除 `internal/agent/capture.go`；app-server 启动时由 `OnThread` 直接写入精确 `threadID` |
| 多 CLI TOML 适配器体系（`agents/*.toml`） | **已移除** | 删除 `internal/agent/registry.go`、`agent.go`、`builtin/` 与 `config.AgentsDir()`；反思与试跑直接按 Codex exec 组装参数 |
| Web 看板写控制通道与 `/api/.../screen` 代理路由 | **已移除** | Web Sessions 改为只读流式展示，`board/live` 移除 `SendMessage`/`Interrupt` 控制协程 |
