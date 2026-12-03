# 会话恢复与 keepalive

> 原生 CLI 会话的保存、手动恢复、自动重启，以及恢复流程的验收脚本。

daemon 管理每个成员的 Codex app-server 进程，并在退出时记录状态、把成员名下进行中的任务退回 `pending`、通知 leader。服务也会定期检查进程是否还在运行。

`spawn` 在 Codex 建立线程时保存线程 ID。旧版 subprocess 或 tmux 留下的 Codex 会话可用同一线程 ID 在 app-server 中续接。旧记录的 ID 缺失时，可用 `session save` 提供准确 ID。

```bash
team-worker session show my-team --agent alice
team-worker session save my-team --agent alice --session-id <原生会话ID>
team-worker session clear my-team --agent alice   # 不带 --agent 时清除整个团队的会话
team-worker agent resume my-team alice --dry-run
team-worker agent resume my-team alice

# keepalive 默认关闭；开启后在未经批准的退出后续接同一会话。
team-worker spawn --team my-team -n alice --keepalive --max-restarts 3 --restart-delay 1s -- codex
```

恢复复用原 CLI 命令、工作目录和权限设置，并重新读取团队说明、成员提示词和当前任务。已有运行中的同名 Agent 时拒绝恢复，可用 `--replace` 明确替换。`agent resume` 支持 `--task`（或 `--task-file`）、`--keepalive`、`--max-restarts`、`--restart-delay` 覆盖保存的设置。

续接由 daemon 在它所在的机器上执行，所以在本机用 `team-worker --remote <名字> agent resume <团队> <成员>` 续接服务器上的成员，和在服务器上执行完全一样。会话 ID 仍为空的成员（比如 Codex 还没建立线程就退出）续接不了。

开启 keepalive 后，未经批准的退出均受重试上限约束；默认最多连续重启 3 次，等待时间逐次加倍、最长 1 分钟，一次运行达到 1 分钟后重置连续次数。重启沿用 spawn 时的环境变量层（运行配置、模板和 `--env`）。原生会话 ID 缺失时停止恢复并报错。每轮进程使用独立 `run_id`，旧进程的退出回报不会修改新一轮的状态。退出时任务仍退回 pending，恢复后需重新检查任务归属并领取。

`agent stop`、批准 shutdown 和 `team cleanup` 会先保存停止意图，阻止后续重启。要让成员保持停止，使用 `agent stop`。

daemon 启动时会自动续接各团队上次关停时留下的成员。成员必须有保存的线程 ID，记录为运行中或中断退出，进程已结束且没有停止意图。`team-worker agent restore` 手动执行同样的恢复并列出结果，正在运行的成员会被跳过。

`session clear` 删除保存的会话记录，用于换 CLI、上下文太长想重开或会话损坏的情况；原生 CLI 的历史文件不受影响。清除后 `agent resume` 会报错，按模板启动的脚本（比如先查会话、有就续接的恢复脚本）会改为全新启动。正在运行的 Agent 不会被停止，但它退出后 keepalive 不再重启它；要立即换成新会话，先 `agent stop` 再重新 `spawn`。

数据库只保存会话标识和启动信息，原生 CLI 的历史文件仍需保留。环境变量的值不随会话保存；通过模板或 `--env` 设置的变量，手动恢复时需在 daemon 的环境或新的 `--env` 参数中提供。续接通过 Codex app-server 加载保存的线程 ID。

恢复流程的可重复验收（使用隔离数据目录，不影响现有团队）：

```bash
make build
python3 scripts/verify-sessions.py --bin-dir bin

# 真实 Codex 会话验收，发起两次模型请求：
python3 scripts/verify-native-sessions.py --client codex --timeout 180 -- codex
```

`verify-native-sessions.py` 检查准确会话 ID、新一轮 Run ID 和不调用工具的暗号回忆；日志保留在输出的临时目录。
