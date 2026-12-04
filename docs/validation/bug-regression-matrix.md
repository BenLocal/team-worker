# 历史缺陷到属性测试追溯矩阵

本表盘点仓库全部 67 条 `fix` 提交，把仍在运行代码中的缺陷归入 Go `Fuzz*` 属性测试或回归测试，把已随旧子系统（tmux、OpenBao、dsh、旧 supervisor、自研 Markdown 渲染器）移除或属于容器/脚本/提示词的提交如实标注原因。

## 汇总

- 历史 `fix` 提交总数：**67**
- 已由 `Fuzz*` 属性测试覆盖（23 个 `Fuzz*` 函数，分布在 10 个包）：**29** 条提交（覆盖全部仍在运行的核心逻辑缺陷）
- 已有针对性单元 / 浏览器 / 集成回归测试（外部依赖、UI 交互或 CLI/Git 流程）：**17** 条提交
- 对应子系统已移除（tmux / OpenBao / dsh / 旧 supervisor / 非 Codex 适配器 / 旧 `markdown.js`）：**11** 条提交
- 容器脚本、Nginx 配置或提示词文案改动（无 Go 运行态函数可 fuzz）：**10** 条提交

## 全量对照表

| 提交 | 缺陷摘要 | 状态 | 对应属性测试 / 证据 |
|---|---|---|---|
| `f8aef53` | SQLite 路径含 `#`/`?`/`%` 被当成 URI 参数重定向 | 属性测试 | `internal/store/bug_property_fuzz_test.go:FuzzSQLiteLiteralPaths`, `internal/transcript/bug_property_fuzz_test.go:FuzzTranscriptOpenPermissionsAndLiteralPath` |
| `0f4e354` | 未初始化成员记忆报错暴露内部十六进制目录路径 | 属性测试 | `internal/memory/bug_property_fuzz_test.go:FuzzUninitializedMemoryHidesInternalPaths` |
| `6dc2de1` | 客户端主动断开被记成 daemon 停机错误日志 | 属性测试 | `internal/server/bug_property_fuzz_test.go:FuzzClientDisconnectNotLoggedAsShutdown` |
| `740af38` | 切团队抛异常且登录页缺内联 SVG 图标 | 属性+浏览器测试 | `internal/board/bug_property_fuzz_test.go:FuzzProtectRedirectAndHeaders`, `internal/board/web/tests/team_switch_test.cjs` |
| `0382250` | 恢复会话未要求确认协议；VACUUM 后未截断 WAL | 属性+单元测试 | `internal/runner/bug_property_fuzz_test.go:FuzzResumePromptRequiresProtocolAck`, `internal/transcript/transcript.go` |
| `3a4a013` | app-server 握手 `clientInfo.name` 必须为 `codex` | 协议回归测试 | `internal/appserver/appserver_test.go`, `internal/chat/codex_test.go` |
| `ec460c0` | 空 `receive?wait` 触发 hub 空转；`transcripts.db` 权限未锁 0600 | 属性测试 | `internal/server/bug_property_fuzz_test.go:FuzzEmptyReceiveWaitNeverSpinsHub`, `internal/transcript/bug_property_fuzz_test.go:FuzzTranscriptOpenPermissionsAndLiteralPath` |
| `71290b7` | `providers.yaml` 缺 model 时未应用 codex effort；部署超时静默通过 | 单元测试 | `docker/ops/magpie_test.go` |
| `1ff1e6d` | 旧适配器 `prompt_subprocess` 解析顺序 | 子系统已移除 | `internal/agent/registry.go` 已随非 Codex 适配器清理 |
| `f12d409` | 看板 transcript `limit` 校验、WS 重连与 Markdown 占位符 | 属性+单元测试 | `internal/board/bug_property_fuzz_test.go:FuzzBoardTranscriptLimitValidation`（旧 `markdown.js` 已由 Streamdown 替代） |
| `748e56c` | keepalive 重启竞态（`PreviousRunID`）、关闭顺序与 Nudger 超时 | 属性测试 | `internal/store/agent_run_fuzz_test.go:FuzzReplacedAgentRunRejectsLateWrites`, `internal/server/bug_property_fuzz_test.go:FuzzBlockedAgentDeliveryAndEscalation` |
| `f2304ac` | 启动发布顺序、RPC 超时、屏幕行数溢出与 `pid <= 1` 误杀 | 属性测试 | `internal/appserver/bug_property_fuzz_test.go:FuzzAppServerScreenAndUTF8Truncate`, `internal/proc/bug_property_fuzz_test.go:FuzzScreenHistoryClampNeverPanics`, `FuzzStopNeverSignalsInvalidPID` |
| `cbf2e96` | 部署脚本固定等待 60s 导致超时 | 脚本/配置 | `scripts/deploy-compose.sh` |
| `cb4b3ce` | 看板断线重连后对话流遗漏与旧响应覆盖 | 浏览器集成测试 | `internal/board/web/tests/stream_reconnect_test.cjs`, `internal/board/live/live_test.go` |
| `7c879fd` | 同一成员并发热同步指令乱序覆盖与关闭泄漏 | 属性测试 | `internal/server/bug_property_fuzz_test.go:FuzzInstructionSyncCoalescesAndSerializes` |
| `576b20d` | turn 进行中多次更新指令后旧值覆盖新值 | 单元测试 | `internal/appserver/readloop_test.go` |
| `5433151` | 旧 supervisor 每次重启沿用旧 Run ID 上下文 | 子系统已移除 | `internal/cli/supervise.go` 已移除，由 daemon 托管 app-server 替代 |
| `9612b1a` | 容器退出卡死；`writeAtomic` 失败残留凭据临时文件 | 属性测试 | `docker/ops/bug_property_fuzz_test.go:FuzzWriteAtomicLeavesNoTempOnFailure`, `docker/ops/env_test.go` |
| `ce63b58` | 看板 transcript 上限 200→1000 且拒绝非法 limit | 属性测试 | `internal/board/bug_property_fuzz_test.go:FuzzBoardTranscriptLimitValidation`, `internal/server/agentops_test.go` |
| `0b8b7a0` | 热同步指令丢失 worktree 上下文或在记忆读取失败时清空记忆段 | 单元测试 | `internal/runner/runner.go` |
| `f698be0` | 握手失败误报退出；UTF-8 截断破码；强杀进程组 | 属性+单元测试 | `internal/appserver/bug_property_fuzz_test.go:FuzzAppServerScreenAndUTF8Truncate`, `internal/transcript/bug_property_fuzz_test.go:FuzzTruncateContentUTF8AndBounds`, `internal/appserver/readloop_test.go` |
| `3b9e79e` | 验证脚本清理 tmux / 非 Codex 选项 | 脚本/配置 | `scripts/verify-*.py` |
| `6f29df5` | 负 `lines` 参数导致 `proc.Screen` 切片越界 panic | 属性测试 | `internal/proc/bug_property_fuzz_test.go:FuzzScreenHistoryClampNeverPanics` |
| `92ccdad` | keepalive 无限重启并覆盖已保存上限与延迟 | 属性测试 | `internal/runner/bug_property_fuzz_test.go:FuzzKeepAliveRestartBounds` |
| `1165df4` | 看板 WS 控制命令阻塞读循环导致断连和中断被堵 | 并发单元测试 | `internal/board/live/live_test.go` |
| `bb3f0eb` | 退出前漏排空管道、超长行卡死扫描器、共享 item metadata 竞态 | 并发+竞态测试 | `internal/appserver/readloop_test.go`（`go test -race`） |
| `6ee4318` | 带 info string 的代码块导致自研 Markdown 死循环 | 子系统已移除 | `internal/board/web/src/markdown.js` 已由 Streamdown 替代 |
| `f24f21f` | 容器入口增加 daemon 自愈 watchdog | 脚本/配置 | `docker/container-entrypoint.sh` |
| `cec91b1` | 长时间运行维护静默、blocked Leader 升级 operator、lock 预检 | 属性测试 | `internal/store/bug_property_fuzz_test.go:FuzzStoreMaintainSilenceAndRetention`, `internal/server/bug_property_fuzz_test.go:FuzzBlockedAgentDeliveryAndEscalation` |
| `c64a230` | 提示词要求缺陷报告附用户路径证据 | 提示词/文档 | `internal/spawn/prompt.md` |
| `d2464df` | 飞书团队状态回复遗漏各成员运行状态 | 属性测试 | `internal/chat/bug_property_fuzz_test.go:FuzzTeamStatusIncludesAllMembers` |
| `bf17a40` | 等待范围审查未绑定任务版本导致旧审查误过 | 属性测试 | `internal/store/bug_property_fuzz_test.go:FuzzWaitReviewVersionInvalidation` |
| `0495f02` | 长列表压缩审批页签高度 | UI 布局测试 | `internal/board/web/tests/approvals_layout_test.py` |
| `9ad8a1b` | Leader 协作提示词与返工归属规则 | 提示词+单元测试 | `internal/spawn/spawn_test.go` |
| `0e6a836` | 明文 HTTP 下复制团队名回退选区复制 | 浏览器测试 | `internal/board/web/tests/clipboard_test.cjs` |
| `50e6133` | tmux 启动命令超长改走启动文件 | 子系统已移除 | tmux 后端已移除 |
| `bfe3877` | 旧 supervisor 在 daemon 重启期间未重试 | 子系统已移除 | `internal/cli/supervise.go` 已移除 |
| `4a21ebb` | 崩溃信号退出码与中断退出混淆导致重启恢复已崩溃成员 | 属性测试 | `internal/store/agent_run_fuzz_test.go:FuzzRestorableAgentEligibility` |
| `b4ede15` | 对 blocked 成员误投递消息且未向 Leader 告警 | 属性测试 | `internal/server/bug_property_fuzz_test.go:FuzzBlockedAgentDeliveryAndEscalation` |
| `d0c2e1b` | 投递失败时消息从收件箱丢失 | 属性测试 | `internal/store/regression_fuzz_test.go:FuzzInboxDeliveryOrder` |
| `7b5459d` | 最后一个前置任务解除后未通知任务 owner | 属性测试 | `internal/store/regression_fuzz_test.go:FuzzTaskBlockerResolution` |
| `70ef788` | 接受不存在或已完成的前置依赖且无法移除阻塞项 | 属性测试 | `internal/store/regression_fuzz_test.go:FuzzTaskBlockerResolution` |
| `3304be0` | 信号终止被记为 `stop_requested` 导致无法自动恢复 | 属性测试 | `internal/store/agent_run_fuzz_test.go:FuzzRestorableAgentEligibility` |
| `4b31d3b` | Docker 构建上下文遗漏 Nginx session 片段 | 脚本/配置 | `docker/Dockerfile.dockerignore` |
| `33f2ef7` | 升级前子路径 session cookie 未迁移到 `Path=/` 及 `?next=` 重定向 | 属性测试 | `internal/board/bug_property_fuzz_test.go:FuzzProtectRedirectAndHeaders` |
| `8b45037` | OpenBao 登录检查日志 | 子系统已移除 | `docker/ops/openbao.go` 已移除 |
| `697e9ba` | OpenBao Raft 兼容修复 | 子系统已移除 | `docker/ops/openbao*.go` 已移除 |
| `7b7d5c0` | 看板全部终端网格布局高度抖动 | 前端样式 | `internal/board/web/src/style.css`, `main.js`, `terminals.js` |
| `681df8c` | `context` 把检出的 PR 提交误算成成员提交且漏报未提交文件 | Git 集成测试 | `internal/workspace/workspace_test.go`, `internal/cli/workspace_test.go` |
| `ee097e0` | 旧构建器 entrypoint 权限 | 脚本/配置 | `scripts/deploy-compose.sh` |
| `49c70b8` | 清理陈旧 dsh session mount | 子系统已移除 | dsh 适配器已移除 |
| `9d48140` | `context` 对比落后于上游的本地基线分支 | Git 集成测试 | `internal/workspace/workspace_test.go` |
| `f5d979b` | 事务取消返回 `sql.ErrTxDone` 而非 `context.Canceled` | 属性测试 | `internal/store/bug_property_fuzz_test.go:FuzzCanceledTxReportsContextError` |
| `f636249` | `board serve` 对远程服务误查本地 `/v1/access-key` | 单元测试 | `internal/client/remote_test.go` |
| `c3dcd96` | 容器通过环境变量统一 autostart 配置 | 脚本/配置 | `docker/Dockerfile`, `docker/container-entrypoint.sh` |
| `985aa6d` | Magpie 拒绝模型时容器无限重启 | 单元测试 | `docker/ops/magpie_test.go` |
| `cb1b8e3` | `teamworker.py wait` 遇到单次瞬态错误直接退出 | Python 测试 | `skills/teamworker/tests/test_teamworker.py` |
| `e26012e` | 画面识别把编号回复误判成交互菜单 | 子系统已移除 | `internal/agent/agent.go` 已随 tmux 移除 |
| `1515562` | 容器入口先做 Magpie 初始化导致双 daemon 锁冲突 | 脚本/配置 | `docker/container-entrypoint.sh` |
| `ddf0264` | `Referrer-Policy: no-referrer` 导致明文 HTTP 登录被跨源拦截 | 属性测试 | `internal/board/bug_property_fuzz_test.go:FuzzProtectRedirectAndHeaders` |
| `c692c0f` | 误杀复用的 tmux pane ID | 子系统已移除 | tmux 后端已移除 |
| `7baebfe` | 记录 agent 所在主机避免跨机误探活与误杀 | 单元测试 | `internal/proc/host_test.go`, `internal/cli/remote_agent_test.go`, `internal/server/nudge_test.go` |
| `c6185f6` | Codex 工作区路径别名匹配 | 子系统已移除 | `internal/agent/capture.go` 已随 app-server 替代 |
| `7f7c89e` | dsh headless 续接参数 | 子系统已移除 | dsh 适配器已移除 |
| `78d4881` | 终端高度保持与 IME 定位 | 前端测试 | `internal/board/web/tests/terminal_input_test.py` |
| `e5b034e` | 终端窗口尺寸自适应 | 历史前端（tmux） | 已由 app-server 对话视图替代 |
| `bb30d0a` | Nginx 反向代理透传头与 tmux 3.3 兼容 | 脚本/配置 | `docker/nginx*.conf`（tmux 部分已移除） |
