# AGENTS.md

> 本文件是 Claude Code 唯一自动加载的项目契约（`CLAUDE.md` 软链到此）。**核心准则写在本文件**；细化规范拆到 `docs/agents-dot-md/*`、经验沉淀放 `docs/memory/*`（都不自动加载，按需查阅）。下方《项目 Skill 索引》《模块文档索引》《记忆索引》由 agents-dot-md skill 的 `reindex.py` 生成，勿手工编辑标记之间的内容。

## 工作区规则
- 作用范围：本规则适用于当前仓库及所有子目录。
- 交流语言：默认使用简体中文；仅在用户明确要求时使用英文（详见 `docs/agents-dot-md/translation.md`）。
- 代码注释：源码中的注释（含 doc comment）、日志、错误信息和 CLI 帮助文本一律使用英文；文档仍用中文。
- 修改原则：仅做最小、精确改动，避免无关重构。
- 安全原则：未经明确授权，不执行破坏性 git / 文件操作。
- 脱敏原则（强制）：任何入库内容（代码、测试数据、文档、skill、`docs/memory/`、提交信息）都不得出现真实部署信息：服务器地址和主机编号、内网 IP 和端口、宿主机路径、内部域名、真实账号和邮箱（DCO 签名行除外）、业务团队和仓库名、镜像标签、密钥和变量名、会话 ID。一律换成占位符（`<部署主机>`、`<部署目录>`、`<团队>`、`<远程名>`）或示例值（`team-worker.example.internal`、`192.0.2.x`、`user@example.com`、远程名 `prod`）。写之前先问自己：这段话公开后会不会暴露部署细节。内网 IP 和邮箱由 `scripts/check-sensitive.sh`（CI 执行）拦下，其余靠自检；漏进历史后要改写历史才能清掉，代价很大。
- 验证要求：代码改动后至少跑 `make fmt && make vet && make test`，并发路径补跑 `go test -race ./...`；汇报完成前按 `docs/agents-dot-md/coding-guidelines.md`《完成前先证明它真的能用》说明证据。
- 接续工作：用户说「继续」而当前会话没有上文时，先用 `/agents-dot-md recall` 从最近的会话和 git 现场重建进度，不要让用户重述。
- 自检要求：代码改动后必须逐条对照 `docs/agents-dot-md/code-checklist.md`（多语言仓库还有其中索引的 `code-checklist/<lang>.md`），全部符合才算完成。

## 编码行为准则（Karpathy 防错指南）
1. **先想后写**：不臆测、不藏困惑；多种解读先摆选项让用户拍板；有更简单实现就直说。
2. **简单优先**：只写当前所需最小代码，不提前抽象、不加没要求的防御。
3. **外科手术式改动**：只动该动的；不顺手重构没坏的；只清理本次改动产生的孤儿。
4. **目标驱动**：把任务转成可验证目标（先写复现 / 非法输入测试再改），多步任务先给带验证点的计划。

> 可执行细则与「改动落地规则」见 `docs/agents-dot-md/coding-guidelines.md`。

## 代码 checklist（强制）
> ⛔ 每次写完 / 改完代码，**必须逐条对照 `docs/agents-dot-md/code-checklist.md` 自检**；多语言仓库的语言专项拆在 `code-checklist/<lang>.md`（`code-checklist.md` 里有索引），改了哪种语言就同时对照哪份。全部符合才算完成；不符合的先改到符合，不要留给评审或线上发现。通用条目追加到 `code-checklist.md`，某种语言的条目追加到该语言的文件。

## 架构与技术栈
> 动结构 / 加模块 / 接外部依赖前读 `docs/agents-dot-md/architecture.md`（组件边界、分层、关键链路、设计决策）；
> 写代码前读并遵循 `docs/agents-dot-md/tech-stack.md`（技术选型、数据访问与配置约定、构建与验证命令）。与本文件冲突时以本文件为准。

## 技能整理（Skill 维护）
本仓库自带的项目 skill 放在仓库任意位置的 `skills/<name>/SKILL.md`（含各业务模块子目录下的 `skills/`；YAML frontmatter 至少含 `name` / `description`，可带脚本 / 资源同目录）。它们随仓库分发、对所有克隆生效；全局 skill（`~/.claude/skills/*`）不入库，本索引不收录。

- 新增 / 改名 / 删除 skill，或改了 `SKILL.md` 的 `description` 后，在仓库根运行 `python3 ~/.claude/skills/agents-dot-md/scripts/reindex.py .`（Windows 用 `python`）重建下方《项目 Skill 索引》《模块文档索引》与 `docs/agents-dot-md/00-index.md`。
- **不要手工编辑** `<!-- SKILLS:START -->…<!-- SKILLS:END -->` 与 `<!-- MODULES:START -->…<!-- MODULES:END -->` 之间的内容——会被脚本覆盖。
- `description` 写清「何时用 / 触发词」，首句作为索引摘要（脚本取首句）；触发要精准，避免与既有 skill 语义重叠。
- 任务中途发现某个 skill 坏了（步骤过时、命令跑不通、引用的文件不存在），单独修好它，不要悄悄绕过去，否则下一个 agent 还会再踩一遍；修复和当前任务分开提交。

## 记忆记录（Memory）
本仓库的记忆区是 `docs/memory/*.md`——**纯 Markdown，不依赖外部记忆服务，也不需要 LLM key**，你自己用读写文件的工具维护，检索时直接 `grep` / 读文件。

- **何时记**：完成一次排查 / 根因分析 / 踩坑修复后，把「非显然、下次能省事」的结论写下来，别让下一个会话重新推导。
- **记在哪**：按主题聚合到一个文件（如 `docs/memory/build-and-deploy.md`、`docs/memory/known-pitfalls.md`、`docs/memory/external-integrations.md`），不要一条一个文件。文件头两行必须是 `# 标题` 与 `> 一句话摘要`（否则进不了索引）。
- **和记忆服务的分工**：本环境另有记忆服务（如 mem0）时，只和本仓库有关的结论写这里，随 git 共享给团队和其他机器；跨项目的个人偏好和本机环境事实（代理、凭据放在哪、本机工具版本）写记忆服务，没有记忆服务就不记，不要写进仓库。同一条事实只写一处。
- **每条怎么写**：一行一条，**绝对日期**打头，写清「现象 → 原因 → 结论 / 做法」；能附证据就附（`文件:行`、命令、报错原文）。结论标明确定程度：实测过或有原文为据的直接写；由几条间接证据推出的标「佐证」并列出证据；推断和推测标「待验证」并写出推理；查过没找到的写明查了哪里。
- **不记什么**：代码结构、git 历史、本文件或模块里已写过的内容；凭据 / 密钥只落未入库的本地文件（如 `dev-env.local.md`），**绝不**写进 `docs/memory/` 或任何入库文件。写进 `docs/memory/` 的内容按上面的《脱敏原则》处理：除了邮箱、手机号、真实姓名换成角色，本机路径写成 `~/…`，摘录的日志去掉 token 和用户数据，部署主机、地址、路径、团队名这些具体指代也都换成占位符；文件名同样不能带主机编号之类的指代。
- 增删主题文件后在仓库根运行 `python3 ~/.claude/skills/agents-dot-md/scripts/reindex.py .` 重建下方《记忆索引》。与某个任务关联的结论，可按需另记到任务系统（如 `vikunja`）的评论里。

## 规则复盘（reflect）
- 本会话里用户对同一类问题纠正了 2 次以上，或用户说「复盘 / 反思最近的对话」时，提议用 agents-dot-md skill 的 reflect 流程（`/agents-dot-md reflect`，步骤见 skill 内 `references/reflect.md`）把纠正收敛进本文件、checklist 或 `docs/memory/`；用户同意后再执行。
- reflect 写回的内容必须脱敏，`reflect.py apply` 会拦下疑似敏感的修改。

## 📇 项目 Skill 索引（全仓 SKILL.md，脚本生成）
<!-- SKILLS:START -->
- **architect** — 动手写复杂功能或重构前，先追踪所有受影响系统，草拟两套不同结构（类型、签名、模块边界）并按单一状态归属与最小调用方认知选定方案，实现过程中持续守住边界 （`skills/architect`）
- **arena** — 对关键架构设计、重构或难题，由 Leader 并行派出 N 名候选者在独立工作区独立产出方案，交叉评审后选定主干并手工嫁接落选方案的优点，最后验证交付 （`skills/arena`）
- **benchmark-checklist** — 汇报或依据性能基准、提速幅度、耗时/内存/吞吐回归数据做决策前，逐项核查真实瓶颈、生产态调优、物理上限、错误率、交替复现、端到端占比与任务是否真实执行 （`skills/benchmark-checklist`）
- **blast-radius** — 改动合并或发布前，找出 grep 看不见的跨模块隐蔽破坏点，并通过运行真实代码证明改动安全所依赖的核心前提 （`skills/blast-radius`）
- **correct** — 从近期提交、回退和评审记录中归类反复出现的同类错误（≥2 次），按「架构消除 → 类型/Lint/CI 拦截 → 行为测试 → 文档规则」由高到低根治，并证明新检查能拦住真实旧错 （`skills/correct`）
- **figure-it-out** — 面对没有现成流程的大规模迁移、多阶段复杂改造或无人值守长任务时，先设计带可证伪完成判据、风险分级、实验循环与审计决策日志的执行剧本（Playbook），再按步推进并逐段验证 （`skills/figure-it-out`）
- **how** — 解答「X 是怎么工作的」、改代码前的架构走查，以及代码放置/归属/分层问题（「应该放哪」「哪个包负责」「这一层合不合适」），产出基于源码的运行机制与心智模型 （`skills/how`）
- **interrogate** — 用户要求运行 /interrogate 或让多个评审独立复现改动或方案的失败场景时使用 （`skills/interrogate`）
- **reframe** — 说不清需求边界或问题本质时，从现有代码、文档和原话出发，先列出候选问题并选定主线，再给出能改变架构选型的专业术语、邻近领域解法与类比失效边界，最后用新术语重写描述 （`skills/reframe`）
- **statechart** — 从代码、协议或设计方案中提取状态机，核查非法状态转换、漏处理事件、并发竞态、死锁与中间态不一致等缺口，并输出带证据的 Mermaid 状态图与缺口清单 （`skills/statechart`）
- **teach** — 结合 how（怎么跑）与 why（为什么这样设计），按对方当前背景与节奏用直白语言讲透一个子系统或改动，不堆术语、不列函数流水账 （`skills/teach`）
- **teamworker** — 从团队外部远程操作已部署的 team-worker 多 Agent 团队（替代原 ClawTeam OpenAPI）：查看团队和看板、给成员派任务、给 Leader 发消息、等任务完成、查 Agent… （`skills/teamworker`）
- **why** — 从 git 历史、提交说明、PR 讨论、ADR 与记忆文档中还原「为什么当初这样设计」「为什么选 Y」「某个阈值或回退的由来」，严格区分原始记录与个人推断 （`skills/why`）
<!-- SKILLS:END -->

## 📂 模块文档索引（docs/agents-dot-md/，脚本生成）
<!-- MODULES:START -->
- [系统架构](docs/agents-dot-md/architecture.md) — 组件边界、关键链路、数据流与设计决策；动结构、加模块、接外部依赖前先看本文。
- [代码 checklist（强制自检）](docs/agents-dot-md/code-checklist.md) — 写完 / 改完代码必须逐条对照的硬性自检清单；新增条目直接追加本文件。
- [编码行为准则（Karpathy 防错指南 · 展开）](docs/agents-dot-md/coding-guidelines.md) — 写 / 改 / 审代码的可执行细则；AGENTS.md 顶层只留四条高压线，细则在此。
- [开发环境 / 推送 / 发布](docs/agents-dot-md/environment.md) — 本地开发数据目录隔离、Git 推送、安装发布。
- [技术栈与实现规范](docs/agents-dot-md/tech-stack.md) — 技术选型、数据访问与配置约定、构建与验证命令；写代码前先看本文，按既有方式扩展。
- [交流与语言约定](docs/agents-dot-md/translation.md) — 默认简体中文交流与文档；代码中的注释、日志和错误信息一律使用英文。
<!-- MODULES:END -->

## 🧠 记忆索引（docs/memory/，脚本生成）
<!-- MEMORY:START -->
- [Agent 会话恢复的参考实现问题](docs/memory/agent-lifecycle.md) — 对照 ClawTeam 时需要注意的会话标识、退出清理和重启判定。
- [部署主机](docs/memory/deploy-server.md) — 在部署主机上更新 team-worker 二进制的做法、重建容器时踩过的坑，以及 OpenBao 的迁移、停用和清理记录。
- [飞书助手回复排查](docs/memory/feishu-assistant.md) — 从 Codex 会话日志定位飞书答复正文丢失。
- [看板终端显示问题](docs/memory/known-pitfalls.md) — Ghostty 终端的浏览器光标、自动高度与网格滚动的排查结论。
- [Magpie 网关兼容问题](docs/memory/magpie-gateway.md) — Claude Code 经 Magpie 转发到各家 Anthropic 兼容接口时踩过的格式坑，以及排查方法。
- [Agent 画面状态判断](docs/memory/screen-detection.md) — 从 tmux 画面和终端标题判断 Agent 空闲 / 工作 / 等用户时踩过的坑与实测结论。
- [长期任务与等待状态](docs/memory/task-progress.md) — 对照任务、检查点和消息判断真实进度，避免将长期职责和已交接的旧轮次当成持续执行。
- [Web 访问鉴权与反向代理](docs/memory/web-access.md) — 看板登录经过 Nginx 路径前缀时的跳转约定和实测问题。
<!-- MEMORY:END -->
