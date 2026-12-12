# 配置、远程调用与 API 参考

> 环境变量、数据目录、HTTP 远程调用、看板访问、日志参数和全部 API。

## 配置

全部环境变量（含 Docker 镜像和脚本用到的）汇总在 [environment-variables.md](environment-variables.md)。

| 变量 | 作用 | 默认值 |
|---|---|---|
| `TEAM_WORKER_DATA_DIR` | 数据目录 | 配置文件中的 `data_dir`，否则为 `~/.team-worker` |
| `TEAM_WORKER_SOCKET` | Unix socket 路径 | `<数据目录>/team-workerd.sock` |
| `TEAM_WORKER_SERVER_URL` | CLI 远程 HTTP(S) 服务地址；显式设为空字符串则使用本地 socket | 配置文件中的 `server_url`，否则未设置 |
| `TEAM_WORKER_API_KEY` | CLI HTTP 与 Web 共用的 Key；服务端设置时覆盖并保存到 SQLite；socket 不需要 | 服务端自动生成并保存在 SQLite，客户端按需提供 |
| `TEAM_WORKER_WEB_BASE_PATH` | 看板在反向代理下的公开路径前缀；Docker 为 `/team-worker` | 空 |
| `TEAM_WORKER_HTTP_ADDR` | daemon 的可选 HTTP 监听地址，可由 `--listen` 覆盖；启用时必须配置 Key | 未设置，不监听 TCP |
| `TEAM_WORKER_AGENT_NAME` | 当前 Agent 名称，作为发件人、锁持有者和默认收件箱 | `agent` |
| `TEAM_WORKER_AGENT_ID` | 当前 Agent ID | 随机生成 |
| `TEAM_WORKER_USER` | 多用户场景下的用户名，收件箱按 `<user>_<name>` 区分；显式空值选择无用户前缀的身份 | 配置文件中的 `user` |
| `TEAM_WORKER_WORKSPACE_DIR` | spawn 为 Agent 设置的工作目录 | 由 spawn 设置 |
| `TEAM_WORKER_WORKSPACE` | daemon 的工作区模式：`auto`、`always` 或 `never`，决定 spawn 是否给 Agent 建 git worktree（见 [workspaces.md](workspaces.md)） | 配置文件中的 `workspace`，否则 `auto` |
| `TEAM_WORKER_DEFAULT_PROFILE` | daemon 在 spawn 没指定 `--profile` 时用的运行配置（见 [profiles.md](profiles.md)） | 配置文件中的 `default_profile` |
| `TEAM_WORKER_NO_AUTOSTART` | 设为任意值时不自动拉起服务 | 未设置 |

配置文件固定为 `~/.team-worker/config.json`，可设置 `data_dir`、`user`、`server_url`、`workspace`、`default_profile` 和 `remotes`（见下文「HTTP 远程调用」里的操作员模式）。`server_url` 会让本机所有命令都走远程，此时 API Key 由环境变量提供；服务端默认值保存在 SQLite。Unix socket 路径不能超过约 100 个字符；数据目录路径较长时，用 `TEAM_WORKER_SOCKET` 把 socket 放到短路径下。

`team-worker config show|get|set` 读写本机这份配置文件里的 `data_dir`、`user`、`server_url`、`workspace` 和 `default_profile`，与 ClawTeam 的同名命令一致：`show` 列出每项的值和来源（`env` 表示来自环境变量、`file` 表示来自配置文件、`default` 表示默认值），`get KEY` 读一项，`set KEY VALUE` 写一项，`VALUE` 为空字符串时删除该项、恢复默认。环境变量优先于配置文件，所以设置了对应环境变量时，`set` 写入的值不生效。`set` 保留文件里的其他内容（`remotes`、`profiles`、`presets` 等），文件权限写为 600；`workspace` 只接受 `auto`、`always`、`never`。`workspace` 和 `default_profile` 由 daemon 读取，连远程服务时要在服务器上设置。

## 数据目录

```
team-worker.db        SQLite 主状态数据库（WAL 模式）
transcripts.db        SQLite 独立对话记录数据库（WAL 模式，保存各 app-server session 与消息历史）
team-workerd.sock     API socket，权限 0600
team-workerd.lock     防止重复启动
team-workerd.log      自动拉起时的服务日志（按大小轮转，旧文件为 .1 到 .5）
team-workerd.out      自动拉起时的启动错误和崩溃输出
workspaces/<team>/<agent>/   spawn 创建的 Agent 工作目录
logs/<team>/<agent>.log      Agent 的运行日志
```

## HTTP 远程调用

服务端启用 HTTP 监听后，使用 SQLite 中保存的共享 Key；首次启动自动生成，也可通过 `TEAM_WORKER_API_KEY` 指定并保存。原有 socket 同时保留：

```bash
team-workerd --listen 0.0.0.0:8082
```

在服务端本机用 `team-worker key show` 读取 Key，再为远程客户端设置同一个 `TEAM_WORKER_API_KEY`，指定服务地址后使用现有命令：

```bash
export TEAM_WORKER_SERVER_URL=http://server-host:8082
team-worker team discover
team-worker task list my-team
team-worker inbox send my-team leader "远程调用测试"

# 临时切回本地 socket，无需提供 Key：
TEAM_WORKER_SERVER_URL='' TEAM_WORKER_API_KEY='' team-worker team discover
```

`team-worker config health` 检查 CLI 依赖的东西，配置不对时先跑它。本地模式检查数据目录能否写入、数据库能否被当前用户以读写方式打开、socket 的权限是否为 0600，以及 daemon 是否应答；远程模式检查服务地址、是否设置了 Key，以及服务端是否应答。它不会启动 daemon：socket 文件还在但 daemon 已经退出时，报告 socket 不应答。发现问题时退出码为 1，`--json` 输出的字段名与 ClawTeam 的 `config health` 一致（`data_dir`、`writable`、`latency_ms`、`teams_count` 等），另有 `problems` 列出发现的问题。服务部署在反向代理的子路径下时，`TEAM_WORKER_SERVER_URL` 要带上这个路径（比如 `http://server-host:28088/team-worker-api`），否则请求会落到代理的其他位置。

team-workerd 在 daemon 所在的机器上启动和停止成员、读取成员终端和原生会话文件。team-worker 通过本地 socket 或 HTTP 调同一组 API。成员继承 daemon 的环境变量，profile、模板和请求里的 `--env` 可以再提供变量。按名称引用的 profile 和模板来自 daemon 的 `~/.team-worker`，`--cwd` 也指 daemon 上的路径。`--task-file`、`--team-prompt-file` 和传给 `launch` 的模板文件由客户端读取后发送。用 `team-workerd --board` 查看实时对话。

### 操作员模式：`--remote`

从团队外部操作某个部署时，把它登记在 `config.json` 的 `remotes` 里，命令前加全局参数 `--remote <名字>`，本机的其他命令不受影响：

```json
{
  "remotes": {
    "prod": {
      "server_url": "http://team-worker.example.internal:28088/team-worker-api",
      "api_key": "<Key>",
      "as": "operator"
    }
  }
}
```

```bash
team-worker --remote prod config health
team-worker --remote prod task list demo
```

- `server_url` 是完整的 API 地址，反向代理加了路径前缀时要带上（Docker 部署是 `/team-worker-api`）。
- 以 `as`（默认 `operator`）的身份发消息和建任务；本机的 Agent 身份变量（`TEAM_WORKER_AGENT_ID`、`TEAM_WORKER_TEAM_NAME` 等）会被忽略，在某个团队的 Agent 会话里执行也不会冒用那个成员的身份。
- 不自动启动本机 daemon；默认不走环境里的代理（服务器地址加入 `NO_PROXY`），需要代理时设 `"use_proxy": true`。
- `task wait` 不带 `--agent` 时读操作员自己的收件箱，不碰 Leader 的；`--task <ID>`（可重复）只等指定任务；查询临时失败会重试，连续 5 次失败才放弃。
- `config.json` 存了 Key 却对其他用户可读时，`config health` 会报为问题；文件权限应为 600。
- 鉴权只看 API Key：持有 Key 就能在服务器上启动、续接和停止成员，包括 `spawn ... -- <任意命令>`，所以 Key 要按服务器登录凭据的级别保管。

HTTP 请求使用 `Authorization: Bearer <API Key>`，包括健康检查在内的所有 API 均校验 Key；缺失或错误时返回 `401 {"error":"Unauthorized"}`。socket 请求按文件权限控制，不校验 Key。共享 Key 的读取接口仅在本地 socket 可用，已认证的远程 HTTP 请求也不能读取它。

远程模式不自动拉起本地 daemon，也不在连接失败后退回 socket。客户端拒绝携带凭据、query 或 fragment 的服务地址，并拒绝自动跟随重定向。HTTPS 可通过反向代理提供。

该配置切换 daemon API 的访问方式。`spawn`、`launch`、进程停止与终端操作仍在运行 CLI 的机器执行，本功能不提供远程进程执行器。

可重复验收（使用隔离数据目录、临时 Key 与本地随机端口）：

```bash
make build
python3 scripts/verify-http.py --bin-dir bin
```

## Web 看板访问

Web 看板由 team-workerd 直接提供：`--board`（环境变量 `TEAM_WORKER_BOARD=1`）让它在 `--listen` 的同一个端口上提供看板，`/v1/` 仍是 API，其他路径是看板，看板的数据在进程内读取。不开 `--board` 时 daemon 不提供网页。`team-worker board serve` 仍然保留，用于在另一台机器上连远程 daemon（设置 `TEAM_WORKER_SERVER_URL`，或用 `--remote <名字>`）查看：它是纯客户端，没有实时终端，各成员的画面由 daemon 读出后定时刷新显示。实时对话视图（接 Codex app-server 的事件流）只在 `team-workerd --board` 提供的看板上有。

Web 看板访问需使用与 CLI HTTP 调用相同的 Key，`board serve` 默认只监听 127.0.0.1；连远程 daemon 时，登录用的就是配置里这个远程的 API Key。默认 Key 自动生成并保存在 SQLite 中，重启复用；可在本机通过 `team-worker key show` 查看。页面登录后，`Service keys` 可查看 Magpie Web Key，默认遮挡并支持显示、复制。 `team-workerd --board-link NAME=URL` 或 `board serve --link NAME=URL`（可重复）在页面顶部显示到其他服务的链接按钮，例如 `--board-link Docs=https://example.com`；daemon 也可以用环境变量 `TEAM_WORKER_BOARD_LINKS`（逗号分隔）。反向代理把看板放在子路径下时，用 `TEAM_WORKER_WEB_BASE_PATH` 指定前缀，例如 `/team-worker`。

`Approvals` 视图分两个子页：`Plans`（计划审批，默认）和 `Join requests`（加入申请），视图标签上的数字是两者待处理的总数。决策由各团队 Leader 自主拍板并事后发消息通知 `operator`，看板不再提供 `Requests` 人工审批入口。

团队标题旁的 `Team prompt` 按钮显示团队公共提示词。每个 Agent 终端卡片的 `Prompt` 按钮和侧栏成员菜单的 `Show prompt` 显示该成员的专属提示词，未启动或已退出的成员也能查看。内容从 store 按需读取，未设置时显示空状态；弹窗支持长文本滚动及 Escape 关闭。

### 飞书自建应用

在内置看板左下角打开 **Settings → Feishu integration**。首次连接时填写 **App ID** 和 **App Secret**，点击 **Save and connect**。daemon 将凭据保存到数据目录的 `feishu.json`（权限 0600）并自动连接。应用配置好后，设置页只需填写当前应用下允许向所有团队发指令的 `open_id`。清空并保存会暂停飞书收件。群聊和私聊的答复回到原飞书消息。

需要更换应用或密钥时，点击 **Application credentials**。页面预填现有 App ID，App Secret 需要重新输入。由 daemon 环境变量管理的凭据在部署环境中更新。

也可在 daemon 所在的机器或容器中，用同一系统账号运行 `team-worker chat feishu setup`，命令会隐藏密钥输入。通过 `FEISHU_APP_ID` 和 `FEISHU_APP_SECRET` 启动 daemon 时，环境变量优先，Web 页面会显示由服务器管理。同一飞书应用应只运行一个接入实例。

团队助手处理自然语言路由、通用问答、团队查询、需确认的团队操作和答复摘要。在数据目录下放置 `feishu-codex/config.toml`，或用 `TEAM_WORKER_FEISHU_ROUTER_CODEX_HOME` 指定专用 Codex 配置目录的绝对路径，重启 daemon 后使用本机 `codex app-server`。该目录需要有效的 Codex 登录或模型服务凭据。Codex 模式会保存并续接飞书会话，工具、Skill、MCP 和插件由专用配置管理。全局授权的问答回合使用 Full Access 和按需审批。在飞书应用启用 `card.action.trigger` 后，可在原会话提交审批或补充信息。可用 `TEAM_WORKER_FEISHU_ROUTER_MODEL` 覆盖该配置的模型。 [查询与确认流程](feishu-call-flow.md#团队助手查询与确认)

未设置专用 Codex 目录时，既有的 `LLM_API_BASE` 和 `TEAM_WORKER_FEISHU_ROUTER_MODEL` 组合继续使用兼容网关。网关需要密钥时提供 `LLM_API_KEY`。 `TEAM_WORKER_FEISHU_ROUTER_ENABLE_THINKING` 默认为 `false`。明确指定团队的 `/tw send <团队> <正文>` 无需等待路由 Agent。

Leader 在本机运行 `team-worker chat reply <团队> <请求编号> "<材料>"` 提交最终结果。用 `--progress` 提交进展。答复到群聊时加 `--group-approved`，确认正文和附件都可以发到发起群。

可重复使用 `--image PATH` 在摘要卡片中预览图片，`--image-reply PATH` 单独回复图片，`--file PATH` 回复可下载的文件，或 `--doc '标题=HTTPS_URL'` 在卡片中显示云文档链接。每次回复最多 8 项。单张图片最多 10 MB，所有本地文件合计最多 30 MB。上传媒体需要飞书应用开通「获取与上传图片或文件资源」权限。详见 [飞书消息工作流](feishu-messaging-spec.md)。

### Vikunja webhook

启用 daemon 的 HTTP 监听。在内置看板打开 **Settings → Vikunja**，选择团队，填入签名密钥和要接收的事件。保存后立即生效，修改过滤规则时留空密钥会保留原来的值。面板显示该团队的 webhook URL。

也可以在 daemon 数据目录中维护权限为 `0600` 的 `vikunja-hooks.json`。原来的字符串写法表示接收全部事件。对象写法支持精确事件名和 `task.*` 这样的前缀，`events` 为 `null` 或省略时接收全部，空数组暂停接收。

```json
{
  "demo": {
    "secret": "<demo 的签名密钥>",
    "events": ["task.created", "task.comment.*"],
    "commands": {
      "/commanda": "总结任务中的待确认事项。"
    }
  },
  "qa": "<qa 的签名密钥>"
}
```

在 Vikunja 的项目设置中添加 webhook，目标填 `https://team-worker.example.internal/api/hooks/vikunja/demo`，并设置与该团队对应的 Secret 和要订阅的事件。daemon 按路径选择团队，用 Vikunja 的 `X-Vikunja-Signature` 验证原始 JSON。这个入口独立于 team-worker CLI 的 API Key。请求体上限为 256 KiB。 [Vikunja webhook 签名](https://vikunja.io/docs/webhooks/#signature-verification)

返回 `202 Accepted` 表示事件已入队，`204 No Content` 表示已验签但被事件规则过滤。后台消费者每秒扫描，并将事件作为 `vikunja` 发出的普通消息投递到当时的 Leader 收件箱。同一团队收到字节完全相同的请求只投递一次。daemon 重启后会继续处理未投递的事件；团队暂时没有 Leader 时，消息继续留在队列里。可用 `team-worker inbox log demo` 查看投递记录。

在 **Settings → Vikunja → Comment commands** 为团队配置命令和提示词，并在 Vikunja 订阅 `task.comment.created`，在本地事件规则中放行它。例如新评论 `/commanda 请关注验收时间` 会把 `/commanda` 的提示词和包含原评论及任务详情的事件一起交给 Leader。命令必须是评论开头的第一个词，支持纯文本或富文本首段的普通文字。普通评论、未匹配命令及编辑评论继续按原事件规则投递。

## 日志

team-workerd 记录这些事件：

- **状态变化**（info 级别）：团队创建和删除、成员加入、任务创建、任务的状态、负责人、锁或依赖发生变化（包括由谁修改）、团队说明更新、Agent 注册和退出、消息发送和广播。消息只记发件人、收件人、类型和字数，不记正文。
- **请求**：出错的请求按 warn 记录（5xx 按 error），带上错误信息；超过 2 秒的请求也按 warn 记为慢请求，长轮询（带 `wait=` 参数的请求）除外。其余请求按 debug 记录。
- **后台任务**：daemon 发现 Agent 已退出、提醒空闲的 Agent。

| 参数 | 环境变量 | 默认 |
|---|---|---|
| `--log-level` | `TEAM_WORKER_LOG_LEVEL` | `info`（可选 `debug`、`warn`、`error`） |
| `--log-format` | `TEAM_WORKER_LOG_FORMAT` | `text`（可选 `json`） |
| `--log-file` | `TEAM_WORKER_LOG_FILE` | 空，写到 stderr |
| `--log-max-size` | `TEAM_WORKER_LOG_MAX_SIZE` | 单个文件达到 20 MB 时轮转 |
| `--log-max-files` | `TEAM_WORKER_LOG_MAX_FILES` | 保留 5 个轮转文件（`.1` 到 `.5`） |

由 CLI 自动拉起的 daemon 写日志到 `<数据目录>/team-workerd.log` 并按上表轮转；启动失败或崩溃时的输出单独写在 `team-workerd.out`。手动在前台运行 `team-workerd` 时，日志写到 stderr，由 systemd、Docker 等负责收集。

## API

服务默认监听 Unix socket，也可用 `--listen` 增加需要 API Key 的 HTTP 监听。请求和响应都是 JSON，出错时返回 `{"error": "..."}`。

| 方法和路径 | 说明 |
|---|---|
| `GET /v1/health` | 返回 `status`、构建版本 `version`、API 协议号 `protocol` 和支持的功能列表 `features` |
| `GET /v1/metrics` | daemon 进程指标，`delivery` 包含投递延迟、合批、重试和实际 RPC 模式 |
| `GET /v1/access-key` | 读取 CLI HTTP 与 Web 共用的 Key，仅限本地 socket |
| `GET/POST /v1/teams` | 列出 / 创建团队 |
| `GET /v1/overview` | 所有团队的概况：leader、成员数、任务数、未读消息数（`board overview` 用它） |
| `GET/DELETE /v1/teams/{team}` | 团队详情 / 删除团队及其全部数据 |
| `POST /v1/teams/{team}/members` | 添加成员 |
| `GET/POST /v1/teams/{team}/join-requests` | 列出（`status`）/ 提交加入申请 |
| `GET /v1/teams/{team}/join-requests/{id}` | 查询加入申请 |
| `POST /v1/teams/{team}/join-requests/{id}/approve` | 批准申请（仅 leader，请求体带 `caller`、可选 `assignedName`） |
| `POST /v1/teams/{team}/join-requests/{id}/reject` | 拒绝申请（仅 leader，请求体带 `caller`、可选 `reason`） |
| `GET /v1/teams/{team}/leader` | 查询 leader |
| `GET/POST /v1/teams/{team}/plans` | 列出（`agent`、`status`）/ 提交计划 |
| `GET /v1/teams/{team}/plans/{id}` | 查询计划 |
| `POST /v1/teams/{team}/plans/{id}/approve` | 批准计划（仅 leader，请求体带 `caller`、`agent`、可选 `feedback`） |
| `POST /v1/teams/{team}/plans/{id}/reject` | 拒绝计划（仅 leader，请求体同上） |
| `PUT /v1/teams/{team}/members/{name}/plan-required` | 打开或关闭成员的计划审批要求（`required`、`user`） |
| `GET/POST /v1/teams/{team}/tasks` | 列出（`status`、`owner`、`priority`、`sort=priority`）/ 创建任务 |
| `GET /v1/teams/{team}/tasks/stats` | 任务统计 |
| `GET/PATCH /v1/teams/{team}/tasks/{id}` | 任务详情 / 更新任务；`result` 保存最终结果，`progress` 追加阶段，`acceptance` 记录业务验收，`kind` / `parentId` 关联目标，`supersededBy` 配合 `status: "superseded"` 交接旧轮 |
| `GET/POST /v1/teams/{team}/checkpoints` | 列出 / 登记单次检查点；登记字段为 `key`、`taskId`、`caller`、`dueAt`、`ackTimeoutSeconds`、`resultDueAt`、`escalateAfterSeconds`、`action`、`expectedEvidence`；时间为带偏移的 RFC3339，时长为秒 |
| `GET /v1/teams/{team}/checkpoints/{id}` | 查询状态、负责人、截止时间、接手 token、结果及超时记录 |
| `POST /v1/teams/{team}/checkpoints/{id}` | `action=ack`（负责人接手）、`complete`（需 `token`、`outcome`、`summary`、`evidence`）或 `cancel`（需 `reason`）；均带 `caller`，空值表示 operator。详见[检查点说明](checkpoints.md) |
| `GET/POST /v1/teams/{team}/schedules` | 列出 / 创建周期计划。创建字段为 `name`、`cron`、`timezone` 和含一个动作的 `action` |
| `GET/PATCH/DELETE /v1/teams/{team}/schedules/{name}` | 查看状态、用 `{"enabled": false}` 暂停或用 `{"enabled": true}` 恢复、删除计划 |
| `POST /v1/teams/{team}/retro` | 生成并投递复盘报告，请求可指定 `day` 和 `timezone`，默认 UTC 的昨天 |
| `GET /v1/teams/{team}/retro/{day}` | 读取已生成的日报 |
| `GET/POST /v1/teams/{team}/retro/changes` | 列出或登记已应用的流程改动，登记要求操作员和已批准计划 |
| `POST /v1/teams/{team}/retro/changes/{id}/rollback` | 操作员用 `caller` 和 `evidence` 登记已完成的回滚 |
| `POST /v1/teams/{team}/messages` | 发消息。点对点类型 `operator_question` 和 `operator_reply` 必须提供 `key`，见下文。可选 `idempotencyKey` 让同一团队内重试返回原消息，同键不同请求返回 409。可选 `expectedLeader` 校验收件箱仍属于指定的现任 Leader。聊天接入可同时提供 `chatBindingId` 和 `chatSenderId`，在同一事务校验接收开关和发送权限 |
| `POST /v1/teams/{team}/broadcast` | 广播给除发件人外的所有成员 |
| `GET /v1/teams/{team}/messages/log` | 消息历史（`limit`、`from`）。传 `cursor=latest` 获取当前水位，或传上次的 `nextCursor` 获取升序分页 `{items,nextCursor,hasMore}`。游标模式支持 `limit` 和 `includeChatEvents=true`，读取不消费收件箱 |
| `GET /v1/chat/settings` | 读取聊天接入的配置版本和团队绑定，含 daemon 保存的 `bindingId` 和初始水位 `startCursor` |
| `PUT /v1/chat/settings` | 按当前 `revision` 保存聊天配置。传 `updateFeishuSender: true` 及 `feishuSender` 设置全局发送者，传 `feishuSender: null` 暂停收件。用 `recipient` 设置主动提醒的默认私聊用户，清除时传 `updateRecipient: true` 和 `recipient: null`。版本冲突时返回 409 |
| `GET /v1/chat/connections` | 读取各聊天应用的连接状态和已应用版本 |
| `POST /v1/chat/connections` | 聊天接入端登记应用并报告连接和配置状态 |
| `GET /v1/chat/blocked` | 最近被发送权限拦下的请求或答复，供看板管理员查看 |
| `POST /v1/teams/{team}/chat/requests/{id}/results` | 本地当前 Leader Run 提交摘要材料。接受 `agentId`、`runId`、`material`、`final`、`groupApproved` 和可选的 `assets`。每项含 `kind`（`preview`、`image`、`file`、`link`）及 `name`，本地文件用 `data` 提交 Base64 编码的字节，链接用 `url` |
| `GET/PUT /api/chat/feishu/app` | 内置看板的登录会话可读取应用 ID 和配置来源。保存请求包含 `appId` 和 `appSecret`，响应只返回应用 ID 和配置来源。凭据由环境变量提供时，保存返回 409 |
| `POST /api/hooks/vikunja/{team}` | 接收指定团队的 [Vikunja webhook](#vikunja-webhook)。验签并写入队列后返回 `202`，过滤时返回 `204` |
| `GET /api/settings/vikunja` | 通过登录后的内置看板读取团队列表、密钥配置状态、事件规则和评论命令 |
| `PUT /api/settings/vikunja/{team}` | 通过登录后的内置看板保存单个团队的设置，接受 `secret`、`events` 和 `commands`（命令到提示词的映射）。省略 `commands` 保留现有命令，空对象清空命令。响应不含密钥 |
| `GET /v1/teams/{team}/inboxes/{agent}` | 查看收件箱但不消费 |
| `POST /v1/teams/{team}/inboxes/{agent}/receive` | 消费消息；`wait=30s` 时长轮询，有新消息立即返回 |
| `GET/PUT /v1/teams/{team}/prompt` | 读取 / 设置团队说明 |
| `GET/PUT /v1/teams/{team}/members/{name}/prompt?user=...` | 读取 / 设置成员专属提示词，`user` 默认空；设置时通知对应成员 |
| `GET /v1/teams/{team}/board` | 看板数据：成员及进程状态、任务、统计、最近消息和待答列表 `operatorQuestions`（为空时省略） |
| `GET/POST /v1/teams/{team}/agents` | 列出 Agent（含实时存活检测）/ 登记已启动的 Agent |
| `GET /v1/teams/{team}/agents/{name}` | Agent 详情，含当前 Run 的 protocol 投递、读取、确认记录 |
| `GET /v1/teams/{team}/agents/{name}/protocol` | 只读当前版本、角色与团队指令，不登记读取 |
| `POST /v1/teams/{team}/agents/{name}/protocol` | `{action: "read" 或 "ack", runId, version}`；校验当前运行实例及版本，ack 要求已读取 |
| `POST /v1/teams/{team}/agents/{name}/exit?run_id=...&code=...` | 按运行标识回报退出并释放任务；无标识的旧回报只适用于旧运行记录 |
| `POST /v1/teams/{team}/agents/{name}/stop?run_id=...` | 保存该轮运行的停止意图 |
| `POST /v1/teams/{team}/agents/{name}/spawn` | 在 daemon 所在机器上启动成员（`agent spawn` 的全部参数，见 `model.SpawnRequest`），返回启动结果；`dryRun` 只检查不启动 |
| `POST /v1/teams/{team}/agents/{name}/resume` | 续接成员保存的原生会话（`model.ResumeRequest`：可覆盖 keepalive、重启次数、任务说明、`--env`、profile），`replace` 先停掉当前进程 |
| `POST /v1/teams/{team}/agents/{name}/terminate` | 停掉成员：登记停止意图（keepalive 不再重启）、结束进程、释放任务 |
| `GET /v1/teams/{team}/agents/{name}/screen?lines=N` | 成员实时输出流（或日志）当前尾部内容 |
| `GET /v1/teams/{team}/agents/{name}/transcript?thread_id=&run_id=&limit=N&before_id=N` | 从 `transcripts.db` 读取成员的 session 和对话记录，可按 thread、run 及分页游标筛选 |
| `POST /v1/teams/{team}/costs/sync?agent=...` | 从 daemon 那台机器上的原生会话文件记录 token 用量 |
| `POST /v1/agents/restore` | 续接所有团队里没有停止意图、记录为运行中或中断退出（退出码 -1）、进程已不在、保存了会话的成员（daemon 启动时自动执行一次），返回每个成员的结果 `model.RestoredAgent` |
| `POST /v1/launch` | 按模板建团队并启动全部成员（`model.LaunchRequest`；`templateText` 是客户端读出的模板文件内容） |
| `GET/PUT /v1/profiles` | 读取 / 整体保存 daemon `config.json` 里的运行配置和端点预设（`profile`、`preset` 命令用它） |
| `POST /v1/profiles/{name}/test` | 在 daemon 上用一句短提示运行一次该 profile（请求体 `prompt`、`cwd`），返回命令、退出码和输出 |
| `POST/DELETE /v1/teams/{team}/harness/conduct` | 让 daemon 开始 / 停止调度团队正在进行的 harness 运行，停止不影响这一轮本身 |
| `POST /v1/teams/{team}/agents/stop` | 批量保存团队的停止意图并返回进程记录 |
| `GET/PUT /v1/teams/{team}/sessions/{name}?user=...` | 读取 / 保存原生会话；保存时校验运行标识 |
| `PUT /v1/teams/{team}/repos` | 替换团队的默认仓库（请求体 `repos`，空数组清除）；路径必须是 daemon 机器上的 git 仓库，保存为主仓库根目录 |
| `GET /v1/teams/{team}/context/diff/{agent}?repo=...` | 成员相对基准分支的改动（`files_changed`、`insertions`、`deletions`、`diff_stat`、`commit_count`、`summary`） |
| `GET /v1/teams/{team}/context/files?repo=...` | 文件到修改过它的成员列表的映射 |
| `GET /v1/teams/{team}/context/conflicts?repo=...` | 被多个成员改过的文件（`file`、`agents`、`severity`） |
| `GET /v1/teams/{team}/context/log?repo=...&limit=50` | 各成员分支上的提交（`agent`、`hash`、`message`、`timestamp`、`files`），按时间倒序 |
| `GET /v1/teams/{team}/context/inject/{agent}?repo=...` | 给成员的上下文 Markdown，`{"context": "..."}` |
| `GET/PUT /v1/teams/{team}/workspaces?agent=...` | 列出团队（或一个 Agent）的 git worktree / 保存一条记录（daemon 的 spawn 用） |
| `DELETE /v1/teams/{team}/workspaces/{agent}?repo=...` | 删除一条 worktree 记录，不动磁盘 |
| `GET /v1/teams/{team}/workspaces/{agent}/status?repo=...` | 各 worktree 未提交改动的 diff 统计 |
| `POST /v1/teams/{team}/workspaces/{agent}/checkpoint` | 提交 worktree 里的全部改动（请求体 `repo`、`message`） |
| `POST /v1/teams/{team}/workspaces/{agent}/merge` | 全部试合并通过后合并回基准分支（`repo`、`target`、`noCleanup`）；拒绝时返回 `status: merge_failed` |
| `POST /v1/teams/{team}/workspaces/import` | 登记 ClawTeam workspace registry（请求体 `file`，默认 daemon 机器上该团队的）里仍然存在的 worktree |
| `POST /v1/teams/{team}/workspaces/cleanup` | 删除一个 Agent（`agent`）或整个团队的 worktree，保留有未合并提交的分支 |
| `GET/POST /v1/teams/{team}/snapshots` | 列出团队的快照（新的在前）/ 保存一份快照（请求体可带 `tag`） |
| `POST /v1/teams/{team}/snapshots/{id}/restore` | 用快照替换团队的状态（请求体 `dryRun` 为真时只返回数量）；团队有运行中的 Agent 时返回 409 |
| `DELETE /v1/teams/{team}/snapshots/{id}` | 删除快照 |
| `GET/POST /v1/event-hooks` | 列出全部事件 hook（按执行顺序）/ 添加一个（`event`、`command`、`team`、`priority`，`action` 只能是 `shell`） |
| `DELETE /v1/event-hooks?event=...&command=...` | 删除一个事件类型的 hook，带 `command` 时只删命令相同的；返回 `{"event": ..., "removed": N}` |
| `POST /v1/event-hooks/test` | 用虚构的事件（`event`、`team`、`agent`）立即执行匹配的 hook，返回事件内容和每个 hook 的退出码与输出 |
| `DELETE /v1/teams/{team}/sessions[/{name}]?user=...` | 删除一个 Agent 的会话，不带名字时删除整个团队的会话；返回 `{"cleared": N}` |
| `GET/POST /v1/teams/{team}/costs` | 用量汇总和明细（`agent` 只筛选明细）/ 上报一次用量 |
| `PUT /v1/teams/{team}/costs/sessions` | 记录一个原生会话的累计 token，按会话覆盖 |
| `GET/PUT /v1/teams/{team}/budget` | 读取 / 设置预算（`budgetCents`、`enforce`），读取时含已花费和是否已耗尽 |
| `GET/POST /v1/teams/{team}/harness` | 列出 harness 运行 / 开始一轮（`goal`、`cli`、`agentCount`、`maxAttempts`） |
| `GET /v1/teams/{team}/harness/{id}` | 运行状态和关卡；`{id}` 可写 `current`，表示正在运行或最新的一轮 |
| `POST /v1/teams/{team}/harness/{id}/advance` | 关卡满足时推进；评审失败时退回 execute |
| `POST /v1/teams/{team}/harness/{id}/approve` | 批准本轮规划者的待审批计划（仅 leader，请求体带 `caller`） |
| `POST /v1/teams/{team}/harness/{id}/abort` | 中止（请求体可带 `reason`） |
| `GET /v1/teams/{team}/harness/{id}/artifacts[/{name}]` | 交付物列表 / 内容 |
| `PUT /v1/teams/{team}/harness/{id}/artifacts/{name}` | 登记或覆盖交付物（`content`，最大 1 MiB） |
| `POST /v1/teams/{team}/harness/{id}/tasks` | 创建属于本轮当前尝试的任务 |
| `POST /v1/teams/{team}/harness/{id}/agents` | 记录为本轮启动的 Agent（`name`、`role`、`phase`） |

```bash
curl --unix-socket ~/.team-worker/team-workerd.sock http://x/v1/teams/my-team/tasks
```

Web 看板（`team-workerd --board` 或 `board serve`）的提示词读取接口：

| 接口 | 说明 |
|---|---|
| `GET /api/service-keys` | 登录后按需读取 Magpie Web Key，响应禁止缓存 |
| `GET /api/service-auth/magpie` | `TEAM_WORKER_MAGPIE_SESSION_LOGIN=1` 时给 Nginx `auth_request` 用：会话有效时返回 204，`X-Magpie-Key` 头带 Magpie Web Key；未开启返回 404 |
| `GET /api/teams/{team}/prompt` | 查看团队公共提示词 |
| `GET /api/teams/{team}/members/{name}/prompt?user=...` | 查看成员专属提示词，`user` 默认空 |

### Run 回放

`run_id` 是 team-worker 记录的运行 ID。成员续接同一 Codex thread 后会获得新的 run ID。两个筛选参数同时提供时，消息必须同时符合两者。消息每页按 ID 从小到大返回，默认取最新 100 条，上限 1000 条。指定 run 时用响应的 `nextBeforeId` 作为下一页的 `before_id`，没有该字段时表示已到最早一页。`sessions` 始终列出该成员最近 20 个 run 的摘要。

指定 run 后，`turns` 按轮次 ID 返回本页涉及的轮次边界。新记录的轮次带 `startedAt`、`endedAt` 和 `status`，跨页也能查到完整边界。只有一端或没有边界的轮次显示已有时间。对话库保留每个成员最近 5 个 run 已记录的全部条目，单条工具输出仍按大小截断。

### 投递指标

`GET /v1/metrics` 的 `delivery` 数值从 daemon 启动开始累计。延迟以消息入队到 app-server 确认接收的时间计算，单位为毫秒。

| 字段 | 含义 |
|---|---|
| `batches`、`messages` | 成功投递的批次和消息数 |
| `avgBatchSize`、`maxBatchSize` | 成功批次的平均和最大消息数 |
| `failures`、`retries` | 投递失败次数和实际再次尝试的次数 |
| `turnStarts`、`turnSteers`、`steerShare` | 最终接受消息的 RPC 次数，及 `turn/steer` 在成功批次中的占比 |
| `latencySamples`、`latencyTotalMs`、`latencyAvgMs`、`latencyMaxMs` | 延迟样本数、总和、平均值和最大值 |

### 周期计划动作

每份计划的 `action` 必须包含下列一个动作对象。`timezone` 默认为 `UTC`。

| 动作键 | 字段 |
|---|---|
| `task` | `subject`，可选 `description`、`owner` |
| `message` | `to`、`content` |
| `prompt` | `profile`、`text`，可选 `cwd` |
| `reflection` | `member`，成员带用户时填 `user` |
| `retro` | 空对象 `{}`，报告使用计划的时区 |

### 任务阶段与交接

创建任务支持 `kind`（`task` 或 `goal`，省略为普通任务）及 `parentId`；PATCH 支持修改这两项。

在 `PATCH /v1/teams/{team}/tasks/{id}` 传入 `progress` 追加阶段，例如：

```json
{"progress":{"key":"batch-1","summary":"First batch checked","state":"waiting","reason":"Observation window","nextAction":"Collect the sample","checkpointId":"<checkpoint-id>","artifacts":["reports/batch-1.md"],"verification":"12 cases passed"}}
```

`key`、`summary` 必填，`state` 为 active（默认）或 waiting；waiting 要求非空 reason 和 nextAction，可传 `checkpointId` 关联检查点。服务端填写 reportedAt、reportedBy；同 key 同内容重试不追加，同 key 不同内容返回 409。阶段历史在任务的 `progress` 数组中返回，最终 `result` 不变。

GET 详情、任务列表和看板还返回实时派生的 `executionState`、`nextCheckpoint`、`waitCheckpoint`。executionState 为 active、waiting、unregistered（未登记触发条件）或 follow_up（关联触发已结束，待处理结果）；它不替代任务 status，不代表执行成功。返回的检查点不包含执行 token。

等待报告可附 `waitScope`、`independentWork` 和 `independentTasks`（同团队其他执行任务 ID 数组）。旧客户端省略这些字段仍可登记等待，但不能通过范围复核。GET 详情和列表返回 `waitVersion`、`waitReviewNeeded`，以及已有的 `waitReview`。

Leader 单独 PATCH `{"caller":"<leader-name>","waitReview":{"version":"<waitVersion>","summary":"<核对证据及剩余依赖的依据>"}}` 完成等待范围复核，不能与其他任务修改混传。服务端校验调用者、报告内容、任务引用和触发条件，填写 `reviewedBy`、`reviewedAt`；版本过期返回 409，缺字段或调用者不是 Leader 返回 400。CLI 对应 `task review-wait TEAM TASK_ID --version ... --summary ...`。调用者沿用现有 caller 身份约定，不新增认证机制。未复核等待仍进入 Leader 空闲协调检查；复核不改变执行窗口或任务依赖。

交接用 `{"status":"superseded","supersededBy":"<replacement-task-id>","result":{"summary":"Completed work and remaining gaps"}}`。它释放旧锁、取消旧检查点，并将验收依赖转给接替任务，不产生 TaskCompleted 事件。旧轮保留在任务列表，`task results` 仍只列 completed。

`tasks/stats` 增加 goals、waiting、superseded；total 保留全部记录数，原状态计数只统计普通执行任务。细节及 CLI 用法见 [任务阶段、等待与轮次交接](task-progress.md)。

### 任务结果报告

`PATCH /v1/teams/{team}/tasks/{id}` 可与 `status: "completed"` 一起传入 `result`：

```json
{"status":"completed","result":{"summary":"已生成报告","artifacts":["reports/output.csv"],"verification":"已检查 12 行数据，全部通过"}}
```

`summary` 必须非空；`artifacts` 为文件路径或 URL 列表，`verification` 为检查方法和结果说明。服务端生成 `reportedAt`。传入 `result` 会整体替换已有报告，省略或传 `null` 则保留原报告。任务详情、任务列表和看板快照返回相同的 `result`；历史任务未上报时不返回此字段。看板 Results 页按任务负责人分组，验证说明是 Agent 的上报内容，不代表系统独立验证。

### 任务业务验收

使用独立的 PATCH 请求设置验收要求或回报单项结果。

```json
{"caller":"operator","acceptance":{"reviewer":"reviewer","required":["Caption timing"]}}
```

```json
{"caller":"reviewer","acceptance":{"report":{"check":"Caption timing","outcome":"passed","evidence":"Measured 0.8 seconds against the recording"}}}
```

Leader 和 operator 可设置验收要求。必验项名称必须非空且唯一，重复提交相同的必验项会保留逐项记录。指定的验收人使用必验项名称报告 `pending`、`passed` 或 `failed`，业务验收通过要求每项都有证据并标记通过。待验或失败的报告可附 RFC3339 格式的 `nextAt`。

任务详情、任务列表和看板中的 `acceptance` 返回 `reviewer`、`outcome`、`openedAt` 和 `checks`。每项记录名称、结论及已提交的证据、下次检查时间和回报人。任务执行状态和依赖沿用原有规则。CLI 用法见 [业务验收](task-progress.md#业务验收)。

### 成员个人 Markdown 文档

`POST /v1/teams/{team}/members/{name}/memory/{action}?user=...` 使用原有 socket / HTTP 鉴权，支持本地及远程客户端。文档正文、历史、复盘配置和游标保存在 daemon 的文件系统，数据库快照不包含这些资料。完整用法见 [成员个人文档与复盘](agent-memory.md)。

| action | 请求字段 | 结果 |
|---|---|---|
| `init` | 无 | 创建缺失的文档与目录 |
| `list` / `search` | 可选 `query` | `documents`，含路径、正文和 SHA-256 |
| `read` | `path` | 单篇 `documents` |
| `write` | `path`、`content`、`baseHash` | 写入后的 `documents`；版本不符返回 409 |
| `history` | `path` | `history` 中的版本、内容与来源 |
| `rollback` | `path`、`revision`、`baseHash` | 回滚后的 `documents`，保留新历史 |
| `context` | 可选 `runId`、`dryRun` | `context`，完整规则或明确的读取要求 |
| `prepare` | `runId`、可选 `dryRun` | runner 为新运行准备上下文，允许注册前调用 |
| `updates` | 可选 `runId` | 钩子获取尚未提供的当前上下文；无变化时为空 |
| `status` | 无 | `status`，含当前、已提供及确认读取的哈希清单 |
| `ack` | `runId`、`hashes` | 确认当前运行已读取全部当前版本；过期返回 409 |
| `reflect-config` | 可选 `config` | 读取配置或整体替换配置 |
| `reflect` | 无 | 执行一次证据复盘，返回候选 `reflection` |
| `reflect-status` | 无 | 当前配置及最近的复盘状态 |
| `reflect-apply` | `revision` | 成员停止后应用指定候选，保留冲突与部分失败状态 |
| `reflect-discard` | `revision` | 放弃候选，不改正文，记录已处理的证据 |

受管接口仅接受规定范围内的相对 Markdown 路径，拒绝符号链接，正文上限 256 KiB，请求体上限 2 MiB。路径或正文无效返回 400，资料不存在返回 404，版本冲突返回 409。`--json` 的 CLI 返回相同结果结构。

`config.json` 新增可选 `memory` 配置，包含 `root`（默认 `<数据目录>/agent-data`）、`context_bytes`（默认 24576）、`poll_seconds`（默认 10）。更改后重启 daemon 生效，目录不自动迁移。

## 版本检查与消息时间

用 `team-worker --version` 查看 CLI 构建版本。缺少 Git 信息时显示 `dev`，构建时有本地修改会带 `-dirty`。运行 `team-worker --remote prod config health` 查看两端版本、API 协议号和服务端声明的功能。JSON 增加 `cli_version`、`server_version`、`protocol`、`features`。协议不同、缺少所需功能或旧服务端未提供兼容信息时退出码为 1。不同提交只要协议和功能兼容即可。反代路径仍需单独核对。

消息的 `timestamp` 由服务端记录。投递给 Agent 时，消息头显示 UTC 发送时间，批次头显示 UTC 投递时间。正文保留原样，包括作者描述的观测时间和计划时间。执行定时操作前应重新核对系统时钟。

## 等待操作员答复

确实需要用户决定时，Leader 用唯一标识提问。普通消息不进入待答列表。以下示例中团队的 Leader 名为 `leader`。

```bash
team-worker inbox send demo operator --type operator_question --key window-1 "Which window should we use?"
team-worker --remote prod board show demo
team-worker --remote prod inbox send demo leader --type operator_reply --key window-1 "Skip this window."
```

待答列表显示在 Web 看板和 `board show`，不受最近消息条数限制。读取收件箱不会关闭问题。未答满一小时后，daemon 向 operator 收件箱追加一次提醒，重启后会补发到期的提醒。回复使用原标识，关闭后标识不能复用。普通回复和旧消息不自动匹配。此机制沿用收件箱的发送者声明，不能用作身份认证或操作授权，不会自动执行任何操作。
