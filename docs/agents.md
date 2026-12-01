# Agent 适配器与环境变量

团队成员默认通过 Codex app-server 运行（`spawn` 的默认后端），team-workerd 用 stdio JSON-RPC 直接和每个成员的 app-server 进程通信。subprocess 后端仍然保留，用于一次性的批处理运行和反思等内部任务；这时启动哪个 CLI、怎么传参数，交给**适配器**决定：权限参数怎么加，第一条提示词怎么送进去，需要哪些环境变量。

项目只内置 Codex 的适配器。其他 CLI，或者想改内置适配器的行为，都在 `~/.team-worker/agents/<name>.toml` 里声明，不用改代码。

## 怎样选中适配器

命令的可执行文件名（`--` 后面的第一个词，只看文件名，不看路径）会依次和下列适配器比较，用第一个匹配上的：

1. `~/.team-worker/agents/*.toml`，按文件名排序；
2. 内置的 `codex` 适配器；
3. `generic`：不加任何权限参数，提示词从 stdin 传入。

想知道最终选中了哪个适配器、实际会执行什么命令，用 `team-worker spawn ... --dry-run` 查看，它不会启动任何东西。

## 内置适配器

| 名字 | 可执行文件 | 跳过权限确认 | 提示词 |
|---|---|---|---|
| `codex` | codex、codex-cli | `--dangerously-bypass-approvals-and-sandbox` | 作为参数；非交互运行时自动补上 `exec` 子命令 |

`spawn --no-skip-permissions` 会关闭"跳过权限确认"这一列，其余不受影响。

## 适配器文件格式

```toml
# ~/.team-worker/agents/aider.toml
name = "aider"                    # 可省略，默认取文件名
match = ["aider"]                 # 由这个适配器处理的可执行文件名
skip_permissions = ["--yes-always"]
skip_permissions_env = {}         # 跳过权限确认时额外设置的环境变量
prompt = "flag:--message"         # 第一条提示词的传法

inherit = true                    # false：不继承调用者的环境变量，只保留 pass 里列出的
pass = ["PATH", "HOME", "LANG"]
unset = ["OPENAI_ORG_ID"]         # 从环境中去掉的变量
[env]                             # 要设置的变量，值里可以用 ${NAME}
AIDER_MODEL = "${TEAM_AIDER_MODEL}"

# hooks = true                    # 仅在 extends = "codex" 时可用：开启 team-worker 的 hook（见下文）
```

`prompt` 的取值：

| 值 | 效果 |
|---|---|
| `arg` | 把提示词作为最后一个参数 |
| `flag:<参数>` | 先加上这些参数，再接提示词。可以写多个，用空格分开，例如 `flag:--print -p` |
| `stdin` | 从标准输入传入 |

**文件里有拼错的字段，或者有不认识的字段，都会直接报错**，不会被悄悄忽略。旧版本里只对 tmux 后端有效的 `prompt_tmux`、`[[startup]]`、`nudge`、`ask_user` 仍然能读，但不再起作用；`prompt = "paste"` 不再支持，改用 `stdin`。`prompt_subprocess` 是 `prompt` 的旧名字，同时写时以它为准。

### 在内置适配器基础上调整

写上 `extends = "codex"` 后，适配器会继承内置 codex 适配器的全部行为，包括自动补 `exec` 子命令这类代码里的特殊处理。文件里写了的字段才会覆盖继承来的设置，其中 `env`、`pass`、`unset` 是在继承的基础上追加。省略 `match` 时，沿用 codex 的可执行文件名，这个文件就会取代内置适配器生效：

```toml
# ~/.team-worker/agents/codex-gateway.toml：所有 codex Agent 都走公司网关
extends = "codex"
unset = ["OPENAI_ORG_ID"]
[env]
OPENAI_BASE_URL = "https://gateway.internal/v1"
OPENAI_API_KEY = "${GATEWAY_KEY}"
```

如果只想对一部分 Agent 生效，就给这个适配器起一个不同的可执行文件名（例如 `match = ["codex-gw"]`，再把 `codex-gw` 做成指向 codex 的软链接），或者改在模板里给对应的 Agent 设置 `env`。

## 环境变量怎样合成

Agent 的环境变量按下表顺序一层层合成，后面的层覆盖前面的层：

| 顺序 | 来源 | 说明 |
|---|---|---|
| 1 | team-workerd 的环境 | 成员由 daemon 启动，所以是 daemon 的环境，不是执行命令的 shell 的；适配器设了 `inherit = false` 时，只保留 `pass` 里列出的变量 |
| 2 | team-worker 的通用修正 | `TERM` 是 `dumb` 或为空时改成 `xterm-256color`；去掉 `TMUX` 和 `TMUX_PANE` |
| 3 | 适配器 | 内置适配器的设置，或者 TOML 文件里的 `env` 和 `unset`；跳过权限确认时，再加上 `skip_permissions_env` |
| 4 | 运行配置（profile） | `--profile` 或默认运行配置的 `env`、`env_map`、端点和 API Key 变量，`--dry-run` 里显示为 `profile <名字>`；见 [profiles.md](profiles.md) |
| 5 | 模板的 `[template.env]` | 只在 `launch` 时生效 |
| 6 | 模板中某个 Agent 的 `env` | 只在 `launch` 时生效 |
| 7 | `--env KEY=VALUE` | `spawn` 和 `launch` 都可以用，可以写多次 |
| 8 | team-worker 身份变量 | `TEAM_WORKER_AGENT_ID`、`TEAM_WORKER_AGENT_NAME`、`TEAM_WORKER_AGENT_TYPE`、`TEAM_WORKER_TEAM_NAME`、`TEAM_WORKER_AGENT_LEADER`、`TEAM_WORKER_DATA_DIR`、`TEAM_WORKER_SOCKET`、`TEAM_WORKER_WORKSPACE_DIR`、`TEAM_WORKER_BIN`，以及有设置时的 `TEAM_WORKER_USER`。前面任何一层试图设置这些变量都会报错 |
| 9 | `PATH` | 在最前面加上 team-worker 所在的目录，确保 Agent 能找到 `team-worker` |

规则：

- 值里的 `${NAME}` 取自**调用者**的环境变量。如果这个变量没有设置，启动会直接失败，并在报错里给出变量名，不会替换成空字符串。这样密钥可以只放在调用者的环境里，模板和适配器文件提交到仓库也没问题。
- team-worker 不会把环境变量的值存进数据库。`--dry-run` 的输出里也只有变量名和它来自哪一层。
- 运行配置引用的密钥（`api_key_env`、`env_map` 的来源变量）在这一层里写成 `${来源变量}`，启动时才从调用者的环境读取，配置文件和合成过程中都不保存密钥本身。

```bash
team-worker spawn subprocess --team demo -n alice --dry-run -- codex
# Adapter:   codex-gateway (~/.team-worker/agents/codex-gateway.toml)
# Command:   codex exec --dangerously-bypass-approvals-and-sandbox <prompt: 1834 chars>
# Environment (values hidden):
#   OPENAI_API_KEY          adapter codex-gateway (...)
#   TEAM_WORKER_AGENT_NAME  team-worker
#   ...
```

`launch` 在创建团队之前，会先对每个 Agent 做一次同样的检查。命令找不到，或者 `${NAME}` 没有设置，都会直接失败，不会留下建了一半的团队。

## 消息投递：消息一到就送给 Agent

app-server 成员不需要自己去查收件箱。team-workerd 为每个运行中的成员起一个 goroutine，消息一写进它的收件箱就被唤醒，通过 app-server 把消息作为新一轮输入发给它（`turn/start`）。

- **按 Agent 状态决定是否投递**：app-server 的事件直接给出状态：一轮进行中是「工作中」（`working`），一轮结束是「等待中」（`waiting`），等待审批或用户输入是「等用户」（`blocked`）。只在「等待中」时投递，消息不会打断正在进行的一轮，也不会替 Agent 回答审批。状态一回到「等待中」，goroutine 就会补上投递。
- **节流**：同一个发送人的消息 30 秒内只投递一次；之后到的消息留在收件箱里，30 秒到了或者有别的发送人的消息要投递时一起送出。
- **刚启动的 Agent**：启动后的前 15 秒不投递，免得和第一条提示词撞在一起。
- **进程已经不在了**：不取消息，消息留在收件箱里，避免取走后投递失败而丢失。
- **投递失败**：取出的消息按原来的顺序放回收件箱，30 秒后再试。单次投递有超时，一个卡住的 app-server 不会拖住其他成员。

`agent list` 的 ACTIVITY 列和看板的成员状态显示的就是上面的状态。状态只属于当前这次运行，Agent 重启后清空，旧进程的上报会被忽略。

### 卡住的成员

成员名下有未完成的执行任务、收件箱是空的，却一直停在「等待中」时，daemon 按下面的节奏处理：

1. 已经连续停了 10 分钟：给它发一条提醒，列出任务 ID 和标题，让它继续，或者登记等待原因、告诉 leader。
2. 距上次提醒 30 分钟后，如果它还停着，再提醒一次。
3. 两次提醒后仍没动静，以 `team-worker` 的名义给 leader 发一条消息，说明是哪个成员、停了多久、卡在哪些任务上。之后不再提醒，直到它名下的任务有了变化。

leader 不按自己名下的任务提醒：成员干活时，leader 停下等待是正常的。所有成员都停下、团队还有未分配或需要复核的任务时，leader 会收到一条协调提醒。

停在「等用户」（审批或提问）的成员不会被提醒。它连续停了 10 分钟后，daemon 以 `team-worker` 的名义告诉 leader 一次（leader 自己卡住时告诉 operator）。它离开这个状态后计时清零，下次再卡住会重新报告。

## Hook（仅 subprocess 后端的 Codex，实验性，默认关闭）

app-server 成员由 daemon 直接投递消息和恢复上下文，不需要 hook。subprocess 后端没有这个通道，可以让 Codex 在准备停下、调用完工具、会话开始时调用 `team-worker hook`：

| Codex 事件 | 调用的命令 | 作用 |
|---|---|---|
| `Stop` | `team-worker hook stop` | 有未读消息或自己名下的待办任务时阻止停下，并把内容交给 Agent；否则最多等 300 秒（leader 600 秒）新消息或任务变化 |
| `PostToolUse` | `team-worker hook post-tool-use` | 每 15 秒最多检查一次收件箱，有新消息时作为附加上下文交给 Agent |
| `SessionStart`（startup、resume、clear、compact） | `team-worker hook session-start` | 会话恢复、清空或上下文被压缩后，重新提供身份、工作目录、团队说明、专属提示词、当前任务和协作规则 |

Codex 只执行**已信任**的 hook：只给某一次会话加上 hook，就得同时加上 `--dangerously-bypass-hook-trust`。这个参数会让这一次会话跳过**所有** hook 的信任检查，包括你自己在 `~/.codex/hooks.json` 里配置的 hook，所以默认关闭。要试用，写一个适配器：

```toml
# ~/.team-worker/agents/codex.toml
extends = "codex"
hooks = true
```

启用后，启动命令里会多出 `--dangerously-bypass-hook-trust` 和 `-c hooks.Stop=…`、`-c hooks.PostToolUse=…`、`-c hooks.SessionStart=…` 三个参数，可以用 `--dry-run` 查看。hook 命令不论成败都以退出码 0 结束；daemon 连不上或输入格式不对时，它什么也不输出，Agent 照常停下或继续工作。
