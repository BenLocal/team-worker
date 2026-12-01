# docs/memory 记忆索引

> 本仓库的记忆区：**纯 Markdown、零外部服务、零 LLM key**，由 agent 自己维护。
> 何时记 / 怎么记 / 不记什么见 `AGENTS.md` 的《记忆记录（Memory）》一节。本文件由 agents-dot-md skill 的 `reindex.py` 生成，勿手工编辑。

- [Agent 会话恢复的参考实现问题](agent-lifecycle.md) — 对照 ClawTeam 时需要注意的会话标识、退出清理和重启判定。
- [部署主机](deploy-server.md) — 在部署主机上更新 team-worker 二进制的做法、重建容器时踩过的坑，以及 OpenBao 的迁移、停用和清理记录。
- [飞书助手回复排查](feishu-assistant.md) — 从 Codex 会话日志定位飞书答复正文丢失。
- [看板终端显示问题](known-pitfalls.md) — Ghostty 终端的浏览器光标、自动高度与网格滚动的排查结论。
- [Magpie 网关兼容问题](magpie-gateway.md) — Claude Code 经 Magpie 转发到各家 Anthropic 兼容接口时踩过的格式坑，以及排查方法。
- [Agent 画面状态判断](screen-detection.md) — 从 tmux 画面和终端标题判断 Agent 空闲 / 工作 / 等用户时踩过的坑与实测结论。
- [长期任务与等待状态](task-progress.md) — 对照任务、检查点和消息判断真实进度，避免将长期职责和已交接的旧轮次当成持续执行。
- [Web 访问鉴权与反向代理](web-access.md) — 看板登录经过 Nginx 路径前缀时的跳转约定和实测问题。
