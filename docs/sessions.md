# 会话恢复与 keepalive

> 原生 CLI 会话的保存、手动恢复、自动重启，以及恢复流程的验收脚本。

Agent 退出时 daemon 会收到通知：app-server 成员的进程由 daemon 直接管理，subprocess 成员由 supervisor 回报退出码。进程如果被直接杀掉、来不及回报，服务定期检查进程，同样能发现。这个 Agent 手上 `in_progress` 的任务都会退回 `pending`，并通知 leader。

`spawn` 会保存原生 CLI 的会话信息，进程退出不删除这些信息。app-server 成员在 Codex 建立线程时记下线程 ID。subprocess 后端的 Codex 不接受新会话的 ID，由 daemon 在退出、查看或恢复时按工作目录和 Agent 身份匹配 `~/.codex/sessions` 里的记录（设了 `CODEX_HOME` 时以它为准）；匹配不唯一时会报错，不自动选择最近会话。其他情况可用 `session save` 提供准确 ID。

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

keepalive 适用于 app-server 和 subprocess，正常退出和异常退出均受重试上限约束；默认最多连续重启 3 次，等待时间逐次加倍、最长 1 分钟，一次运行达到 1 分钟后重置连续次数。重启沿用 spawn 时的环境变量层（运行配置、模板和 `--env`）。原生会话 ID 缺失时停止恢复并报错。每轮进程使用独立 `run_id`，旧进程的退出回报不会修改新一轮的状态。退出时任务仍退回 pending，恢复后需重新检查任务归属并领取。

`agent stop`、批准 shutdown 和 `team cleanup` 会先保存停止意图，阻止后续重启。supervisor 被直接结束后，daemon 运行期间不会自动重新拉起它，可使用 `agent resume` 手动恢复；但这记为中断退出，daemon 下次启动时会自动续接。要让成员一直停着，用 `agent stop`，不要直接杀掉它的进程。

daemon 启动时会自动续接上次关停（比如机器或容器重启）时还在运行的 Agent，所有团队都算：没有停止意图、进程已不在、保存了会话 ID，并且记录为运行中或"中断退出"（退出码 -1：supervisor 被关停信号结束，或 daemon 发现进程已消失）的成员，按保存的命令和 keepalive 设置续接，上下文保留。被 `agent stop` 停下、`--replace` 替换、`team cleanup` 清理、批准关停的会先记录停止意图，不会续接；keepalive 放弃重试时记录的是子进程自己的退出码，也不会续接。子进程被崩溃类信号（SIGSEGV、SIGABRT 等）结束时，记录的退出码是 128 加信号值，和 shell 的约定一样，也不会续接；被 SIGTERM、SIGHUP、SIGINT、SIGKILL 结束时记中断退出，因为关停时 supervisor 和子进程会一起收到这些信号，先看到子进程退出也不能让它失去续接资格。代价是被内存不足杀掉（SIGKILL）的成员会在 daemon 下次启动时续接。supervisor 收到 SIGTERM、SIGHUP、SIGINT 只记中断退出，不算停止意图，所以容器停止不会让成员失去续接资格。

supervisor 和没开 keepalive 时回报退出的 `lifecycle on-exit` 连不上 daemon 时（daemon 正在重启、拉起失败或停止中返回 503）会退避重试，最长 2 分钟，期间不放弃退出记录和 keepalive 重启；daemon 正常应答的错误不重试。没开 keepalive 的 Agent 由 shell 回报退出码，被信号结束时 shell 报的是 128 加信号值，不会续接。`team-worker agent restore` 手动执行同样的恢复并列出结果；它和 daemon 自己的恢复不会同时进行，已在运行的成员不会再起一次。

`session clear` 删除保存的会话记录，用于换 CLI、上下文太长想重开或会话损坏的情况；原生 CLI 的历史文件不受影响。清除后 `agent resume` 会报错，按模板启动的脚本（比如先查会话、有就续接的恢复脚本）会改为全新启动。正在运行的 Agent 不会被停止，但它退出后 keepalive 不再重启它；要立即换成新会话，先 `agent stop` 再重新 `spawn`。

数据库只保存会话标识和启动信息，原生 CLI 的历史文件仍需保留。环境变量的值不随会话保存；通过模板或 `--env` 设置的变量，手动恢复时需在 daemon 的环境或新的 `--env` 参数中提供。只有 Codex 支持按会话 ID 精确恢复（`codex resume <ID>`，非交互时 `codex exec resume <ID>`）；其他 CLI 不支持自动恢复。

恢复流程的可重复验收（使用隔离数据目录，不影响现有团队）：

```bash
make build
python3 scripts/verify-sessions.py --bin-dir bin

# 真实 Codex 会话验收，发起两次模型请求：
python3 scripts/verify-native-sessions.py --client codex --timeout 180 -- codex --skip-git-repo-check --json
```

`verify-native-sessions.py` 检查准确会话 ID、新一轮 Run ID 和不调用工具的暗号回忆；日志保留在输出的临时目录。
