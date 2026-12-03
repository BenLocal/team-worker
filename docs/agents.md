# Agent 运行环境与消息投递

团队成员统一通过 Codex app-server（`codex app-server --listen stdio://`）运行，team-workerd 通过 stdio JSON-RPC 与每个成员通信。

`profile test` 和成员记忆反思会单独执行一次非交互命令：对于 `codex` / `codex-cli` 命令，会自动组装为 `codex exec`（反思默认只读沙箱且通过 stdin 传提示词，试跑默认附带 `--dangerously-bypass-approvals-and-sandbox`）；其他自定义命令则按原样执行并通过 stdin 传入提示词。

团队成员的权限由 `spawn --no-skip-permissions` 控制；网关地址与密钥通过运行配置（[profiles.md](profiles.md)）或模板设置。

## 环境变量怎样合成

Agent 的环境变量按下表顺序一层层合成，后面的层覆盖前面的层：

| 顺序 | 来源 | 说明 |
|---|---|---|
| 1 | team-workerd 的环境 | 成员继承 daemon 的环境 |
| 2 | team-worker 的通用修正 | `TERM` 是 `dumb` 或为空时改成 `xterm-256color`；去掉 `TMUX` 和 `TMUX_PANE` |
| 3 | 运行配置（profile） | `--profile` 或默认运行配置的 `env`、`env_map`、端点和 API Key 变量，`--dry-run` 里显示为 `profile <名字>`；见 [profiles.md](profiles.md) |
| 4 | 模板的 `[template.env]` | 只在 `launch` 时生效 |
| 5 | 模板中某个 Agent 的 `env` | 只在 `launch` 时生效 |
| 6 | `--env KEY=VALUE` | `spawn` 和 `launch` 都可以用，可以写多次 |
| 7 | team-worker 身份变量 | `TEAM_WORKER_AGENT_ID`、`TEAM_WORKER_AGENT_NAME`、`TEAM_WORKER_AGENT_TYPE`、`TEAM_WORKER_TEAM_NAME`、`TEAM_WORKER_AGENT_LEADER`、`TEAM_WORKER_DATA_DIR`、`TEAM_WORKER_SOCKET`、`TEAM_WORKER_WORKSPACE_DIR`、`TEAM_WORKER_BIN`，以及有设置时的 `TEAM_WORKER_USER`。前面任何一层试图设置这些变量都会报错 |
| 8 | `PATH` | 在最前面加上 team-worker 所在的目录，确保 Agent 能找到 `team-worker` |

规则：

- 值里的 `${NAME}` 取自**调用者**的环境变量。如果这个变量没有设置，启动会直接失败，并在报错里给出变量名，不会替换成空字符串。这样密钥可以只放在调用者的环境里，模板提交到仓库也没问题。
- team-worker 不会把环境变量的值存进数据库。`--dry-run` 的输出里也只有变量名和它来自哪一层。
- 运行配置引用的密钥（`api_key_env`、`env_map` 的来源变量）在这一层里写成 `${来源变量}`，启动时才从调用者的环境读取，配置文件和合成过程中都不保存密钥本身。

```bash
team-worker spawn --team demo -n alice --dry-run -- codex
# Adapter:   codex (app-server)
# Command:   codex app-server --listen stdio://
# Environment (values hidden):
#   TEAM_WORKER_AGENT_NAME  team-worker
#   ...
```

`launch` 在创建团队之前，会先对每个 Agent 做一次同样的检查。命令找不到，或者 `${NAME}` 没有设置，都会直接失败，不会留下建了一半的团队。

## 消息投递：消息一到就送给 Agent

app-server 成员不需要自己去查收件箱。team-workerd 为每个运行中的成员起一个 goroutine，消息一写进它的收件箱就被唤醒，通过 app-server 把消息发给它（空闲走 `turn/start`，高优消息进行中走 `turn/steer`）。

- **按 Agent 状态决定是否投递**：app-server 的事件直接给出状态：一轮进行中是「工作中」（`working`），一轮结束是「等待中」（`waiting`），等待审批或用户输入是「等用户」（`blocked`）。
  - `blocked`（等用户）时不投递，避免替 Agent 回答审批。
  - `working`（工作中）时，仅高优消息（`shutdown_request`、来自团队 Leader / `operator` / `"team-worker"` 系统告警）实时走 `turn/steer` 注入；普通平级成员消息等本轮结束回到 `waiting` 后再批量投递。
- **短合批与失败退避**：正常消息走 `500ms` 短合批，将瞬间连续到达的消息合并为一次投递；投递失败时消息按原顺序放回收件箱，等待 `5s` 退避后重试。单次投递有超时，一个卡住的 app-server 不会拖住其他成员。
- **进程已经不在了**：不取消息，消息留在收件箱里，避免取走后投递失败而丢失。

`agent list` 的 ACTIVITY 列和看板的成员状态显示的就是上面的状态。状态只属于当前这次运行，Agent 重启后清空，旧进程的上报会被忽略。

### 卡住的成员

成员名下有未完成的执行任务、收件箱是空的，却一直停在「等待中」时，daemon（每 15 秒检查一次）按下面的节奏处理：

1. 已经连续停了 1 分钟：给它发一条提醒，列出任务 ID 和标题，让它继续，或者登记等待原因、告诉 leader。
2. 距上次提醒 30 分钟后，如果它还停着，再提醒一次。
3. 两次提醒后仍没动静，以 `team-worker` 的名义给 leader 发一条消息，说明是哪个成员、停了多久、卡在哪些任务上。之后不再提醒，直到它名下的任务有了变化。

leader 不按自己名下的任务提醒：成员干活时，leader 停下等待是正常的。所有成员都停下、团队还有未分配或需要复核的任务时，leader 空闲满 10 分钟会收到一条协调提醒。

停在「等用户」（审批或提问）的成员不会被提醒。它连续停了 10 分钟后，daemon 以 `team-worker` 的名义告诉 leader 一次（leader 自己卡住时告诉 operator）。它离开这个状态后计时清零，下次再卡住会重新报告。

## 旧版 CLI Hook 说明

早先为交互式 CLI / `subprocess` 提供的 `team-worker hook` 子命令已移除；`app-server` 成员的消息投递、紧急插话（`turn/steer`）、空闲催办与指令热同步均由 daemon 直接管理。旧适配器 TOML 文件中的 `hooks = ...` 键仍可加载但会被忽略。
