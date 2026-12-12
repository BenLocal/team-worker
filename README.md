# team-worker

team-worker 是一个多团队 Agent 协作平台。同一个 daemon 管理多个团队，通过独立的 Codex app-server 进程运行每位 Leader 和 Worker。成员用 CLI 查任务和收发消息，人可以从 Web 看板查看会话、任务和验收结果。

- `team-workerd`：常驻服务，独占一个 SQLite 数据库，在 Unix socket 上提供 HTTP/JSON API。团队、成员、任务和收件箱都存在这个库里。
- `team-worker`：命令行客户端，可通过本机 Unix socket 或 HTTP 操作远程 daemon，支持 `--json` 输出。

## 安装

需要 Go 1.26 或更新版本，以及 Node.js 22 或更新版本：Web 看板页面（`internal/board/web`，Vite 构建）在 `make build` 时生成并嵌入 `team-worker`，构建产物不入库。

```bash
make build     # 生成 bin/team-worker 和 bin/team-workerd
make install   # 安装到 GOBIN，未设置时为 GOPATH/bin
```

两个程序要放在同一目录，或都在 `PATH` 中。

## Docker 镜像

`./docker/team-worker.sh build` 构建一个开箱即用的镜像，基于 `node:26-bookworm-slim`（Debian 12），team-worker 的三个二进制在宿主机编译后拷进去。镜像里还装了：

- Agent CLI：Codex（`codex app-server`）
- 模型与密钥：Magpie（模型网关和管理界面，插件运行时 Bun；`env.yaml` 管理成员的环境变量和凭据文件）
- 容器与进程：Docker（DinD）、systemd、dbus、Nginx（一个端口转发看板和 Magpie）
- 浏览器与桌面：Playwright + Chromium；Xvfb、AT-SPI、Openbox 组成的虚拟桌面，加上 agent-desktop
- 文档与媒体：LibreOffice（Writer、Calc、Impress）、ffmpeg、Noto CJK 与 DejaVu 字体
- 命令行工具：git、python3、ripgrep、fd、jq、make、sqlite3、curl、rsync、ssh 等

各组件的版本、来源和可替换的构建参数见 [docker/README.md](docker/README.md#镜像里的第三方组件)，版本以 `docker/Dockerfile` 为准。

## 启动服务

```bash
team-workerd                      # 前台运行，Ctrl+C 退出
team-workerd --data-dir /path     # 指定数据目录
```

不手动启动也可以：`team-worker` 第一次连不上服务时，会在后台自动拉起 `team-workerd`，日志写到数据目录的 `team-workerd.log`。设置 `TEAM_WORKER_NO_AUTOSTART=1` 可关闭自动拉起。同一个数据目录只能运行一个 `team-workerd`，第二个会报错退出。

## 使用

```bash
# 建团队并启动 Leader
team-worker team spawn-team my-team -d "构建认证模块"
# 登记成员后才能收到广播
team-worker team add-member my-team alice --agent-type developer

# 建任务，--blocked-by 声明依赖
team-worker task create my-team "实现 OAuth2" -o alice -p high
team-worker task create my-team "编写单元测试" -o bob --blocked-by <任务ID>

# Worker 领取和完成任务；完成后，依赖它的任务自动从 blocked 变回 pending
TEAM_WORKER_AGENT_NAME=alice team-worker task update my-team <任务ID> -s in_progress
TEAM_WORKER_AGENT_NAME=alice team-worker task update my-team <任务ID> -s completed

# 消息
team-worker inbox send my-team leader "OAuth 完成"
team-worker inbox receive my-team --agent leader
team-worker inbox watch my-team --agent leader   # 阻塞监听，服务重启后自动重连

# Leader 等待全部任务完成
team-worker task wait my-team --timeout 3600

# 在当前 shell 里以某个身份操作（身份来自 TEAM_WORKER_* 变量）
eval "$(team-worker identity set --agent-name alice --team my-team)"
team-worker identity show

# 本机配置：查看来源、读写 ~/.team-worker/config.json
team-worker config show
team-worker config set user ann
```

所有命令都支持 `--json`。`task update` 把任务改为 `in_progress` 时，会以调用者身份加锁；其他 Agent 再领取同一任务会报锁冲突，加 `--force` 可强制接管。

加入审批、计划审批、自主决策与汇报、团队说明与成员提示词、用量与预算、阶段编排（harness）、团队快照（`team snapshot/snapshots/restore/snapshot-delete`）和事件 hook（`event hook list/add/remove/test`）见 [docs/collaboration.md](docs/collaboration.md)。

## 启动 Agent

```bash
# 使用 Codex app-server 启动成员
team-worker spawn --team my-team -n alice --agent-type developer --task "实现 OAuth2"
team-worker spawn --team my-team -n bob --task "编写测试" -- codex --model gpt-5
team-worker spawn --team my-team -n dave --task-file task.md        # 较长的任务说明从文件读取

team-worker agent list my-team            # 进程是否存活
team-worker agent screen my-team alice    # 查看实时输出流/日志尾部
team-worker agent transcript my-team alice --limit 50   # 从独立对话数据库 transcripts.db 查看完整对话记录
team-worker agent stop my-team alice      # 停止，手上的任务退回 pending
team-worker lifecycle check-zombies my-team --max-hours 2   # 这一轮已运行超过 2 小时的 Agent，有则退出码为 1
team-worker run codex "修复登录 bug"      # spawn 的简写：启动一个 Agent，团队（默认 default）不存在时以它为 leader 创建
```

`spawn` 登记成员（团队不存在时先建团队并设为 leader），创建工作目录 `<数据目录>/workspaces/<team>/<agent>`（`--cwd` 可换；知道仓库时默认是该仓库的 git worktree，分支 `clawteam/<team>/<agent>`），注入独立的 `TEAM_WORKER_*` 身份变量，为该成员启动独立的 `codex app-server --listen stdio://` 进程，并把协作协议、团队提示词、成员提示词与个人规则作为 session 级 `developerInstructions` 注入（团队提示词、成员提示词或个人规则修改后会自动热同步到运行中的 session）。对话记录单独持久化在 `<数据目录>/transcripts.db`。`--dry-run` 只打印最终命令和每个环境变量的来源，不启动。Agent 退出后，它手上 `in_progress` 的任务退回 `pending` 并通知 leader。

`team spawn-team` 默认通过 `codex app-server` 启动 Leader，沿用 `spawn` 的运行配置选择规则。可用 `--no-start` 只登记 Leader。若启动失败，团队会保留，可以用 `team-worker spawn --team <团队> -n <Leader>` 重试。

- 团队成员通过 Codex app-server 运行；运行配置试跑和记忆反思直接执行单次非交互命令。环境变量、消息投递和提醒见 [docs/agents.md](docs/agents.md)。
- 运行配置（profile）和端点预设（preset）见 [docs/profiles.md](docs/profiles.md)。
- 会话恢复与 keepalive 见 [docs/sessions.md](docs/sessions.md)。
- 成员个人规则、长期记忆和定时复盘见 [docs/agent-memory.md](docs/agent-memory.md)。
- git worktree 隔离（`--repo`、`workspace list/status/checkpoint/merge/cleanup`、多仓库）和跨成员的改动上下文（`context diff/files/conflicts/log/inject`）见 [docs/workspaces.md](docs/workspaces.md)。
- 团队结构固定时，可以用 TOML 模板一条命令建好团队、任务和所有 Agent：`team-worker launch my-template -g "..."`。项目不内置模板，格式见 [docs/templates.md](docs/templates.md)。

## 看板

```bash
team-worker board show my-team     # 终端里查看成员状态、任务和最近消息
team-worker board live my-team     # 终端里每 2 秒刷新一次，Ctrl+C 退出（-i 改间隔）
team-worker board overview         # 所有团队的 leader、成员数、任务数和未读消息数
# board update 只为兼容 ClawTeam 保留：看板总是由任务和消息直接生成，不需要更新
team-workerd --listen 127.0.0.1:8080 --board   # daemon 同时提供 Web 看板，浏览器打开 http://127.0.0.1:8080
team-worker board serve -p 8080    # 另起一个看板进程，用于在别的机器上查看远程 daemon
```

Web 看板的 **Results** 页每个 Agent 默认只显示最新完成的任务和简短结果，展开后可看产出文件、验证说明和历史任务；旧任务没有单独报告时展示任务记录。Agent 完成任务时上报：

```bash
team-worker task update demo <task-id> --status completed \
  --result "已生成报告" --artifact "reports/output.csv" \
  --verification "已检查 12 行数据，全部通过"
```

`--artifact` 可重复传入；没有产出文件时省略。文件路径可复制，HTTP(S) 链接可打开；路径相对于 Agent 的工作目录，不会自动上传文件。验证说明来自 Agent 上报，未填写时显示未上报；旧任务的完成状态不会自动生成报告。再次传入结果参数会整体替换报告；`task get` 也能查看结果。

其他 Agent 可以通过 CLI 读取和整理结果：

```bash
team-worker task results demo                         # 每个负责人最新完成的任务
team-worker --json task results demo --all            # 全部历史，含原始任务记录和结果
team-worker --json task results demo --owner alice    # 单个 Agent 的最新结果
```

JSON 返回任务数组，保留 `id`、`owner`、`description`、`result` 等字段，方便整理者核对上下文。整理后用 `task update demo <task-id> --result ... --artifact ... --verification ...` 写回，任务负责人不变；这会整体替换报告，需要带上要保留的文件和验证说明。只有任务状态是 `completed` 的记录会出现在 `task results` 中。

Web 看板使用与 CLI HTTP 调用相同的 Key，本机用 `team-worker key show` 查看。访问、链接按钮和反向代理子路径的设置见 [docs/reference.md](docs/reference.md#web-看板访问)。

在 **Sessions** 页选择成员的 **Conversation run**，按轮次回放对话并查看起止时间和耗时。CLI 用 `team-worker --json agent transcript demo alice` 查看最近的 run ID，再用 `team-worker agent transcript demo alice --run <run-id>` 查询指定 run。 [回放 API](docs/reference.md#run-回放)

## 阶段进展与轮次交接

`task progress` 追加阶段报告，独立保留最终结果；可关联检查点显示等待原因和下一步。`task update --superseded-by` 结束旧轮并交接未完成依赖，长期目标用 `--kind goal` 与 `--parent` 关联本批任务。命令、重试和统计语义见 [docs/task-progress.md](docs/task-progress.md)。

需要业务验收的任务可用 `task acceptance set` 设置验收人和必验项。验收人用 `task acceptance report` 逐项提交结论和证据。看板首页的 Open acceptance 显示仍待核对的任务，包括已经交付的任务。见 [业务验收](docs/task-progress.md#业务验收)。

## 未来检查与超时告警

`team-worker checkpoint` 登记一次任务观察，由 daemon 持久化计时、投递通知，并跟踪负责人接手和结果回报。到期未接手或未回报时先通知 Leader，仍未解决再通知 operator；任务改派时取消旧检查点。它不会中断成员的长工具调用，也不会代替实际检查。命令和恢复行为见 [docs/checkpoints.md](docs/checkpoints.md)。

用 `team-worker schedule` 按 cron 和时区定期建任务、发收件箱消息、运行 profile 提示词或触发成员复盘。 [周期计划操作](docs/schedules.md)

用 `team-worker schedule create ... --action retro` 发布团队日报，追踪任务耗时、token、重复工具调用和返工。用 `team-worker retro record` 登记已批准改动的目标，后续日报会验证结果。 [团队复盘与只读基线](docs/retro.md)

## 协作规则与 skill

被 `spawn` 启动的 Agent 在第一条提示词里收到协作规则：Leader 收到 Leader Protocol（拆任务、启动 Worker、跟进、审批、收尾），其他成员收到 Coordination Protocol 和 Worker Loop Protocol（领任务、汇报、待命、关闭）。规则写在 [`internal/spawn/prompt.md`](internal/spawn/prompt.md)，编译时嵌入二进制，改这个文件即可调整。

[`skills/teamworker`](skills/teamworker/SKILL.md) 用于从团队外部远程操作已部署的团队（查看看板、派任务、等结果）。

每位 Leader 的协作规则都内置 `interrogate`。需要多位评审独立复现失败场景时，向 Leader 提出 `/interrogate <评审范围>`，或直接说明要并行复现哪些改动。Leader 逐条重跑后汇报已验证的发现。 [`interrogate` skill](skills/interrogate/SKILL.md)

## 参考

- [docs/reference.md](docs/reference.md)：环境变量、数据目录、HTTP 远程调用、日志参数和全部 API。
- [docker/README.md](docker/README.md)：打包 Magpie 和 Nginx 的 Docker 部署，以及镜像里的第三方组件清单。

后续需求见 [TODO.md](TODO.md)。
