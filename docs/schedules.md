# 周期计划

用 `team-worker schedule` 为团队登记周期动作。每个计划使用五段 cron，依次表示分钟、小时、日、月、星期。`--timezone` 接受 IANA 时区名，默认是 UTC。查询结果中的时间用 UTC 显示。

## 登记动作

每个计划执行一个动作。以下命令使用示例团队 `demo`。

```bash
team-worker schedule create demo daily-check --cron '0 9 * * 1-5' \
  --timezone Asia/Shanghai --action task --subject '检查待处理任务' --owner alice

team-worker schedule create demo weekly-reminder --cron '0 10 * * 1' \
  --timezone Asia/Shanghai --action message --to leader --text '汇总本周待验任务'

team-worker schedule create demo weekly-summary --cron '30 10 * * 1' \
  --timezone Asia/Shanghai --action prompt --profile report \
  --text '整理本周进度，输出纯文本摘要'

team-worker schedule create demo weekly-reflection --cron '0 18 * * 5' \
  --timezone Asia/Shanghai --action reflection --member alice
```

- 建任务可加 `--description`，省略 `--owner` 时创建未指派任务。任务元数据包含计划名和原定时间。
- 收件箱消息以 `team-worker` 名义发送，使用现有收件箱和 app-server 投递路径。
- 提示词动作使用 daemon 已配置的 profile。可用 `--cwd` 指定 daemon 上的目录。执行时限为 5 分钟，成功输出的前 16 KiB 可用 `schedule show` 查看。
- 复盘动作沿用成员的证据、profile 和候选审核流程。成员有用户身份时传 `--user`。周期计划本身提供触发时间，适合用来安排替代时段。成员原有的每日复盘可在成员配置里单独关闭。
- 团队复盘用 `--action retro`。计划在所选时区生成前一完整日的团队报告。 [团队复盘](retro.md)

## 查看和管理

```bash
team-worker schedule list demo
team-worker --json schedule show demo daily-check
team-worker schedule pause demo daily-check
team-worker schedule resume demo daily-check
team-worker schedule delete demo daily-check
```

查看详情可核对下一次运行时间、当前尝试次数、重试时间和最近结果。暂停和删除需要等在途档期释放租约。恢复后从当前时间计算下一次匹配时刻。

daemon 重启后会接管过期租约。建任务和写收件箱与档期推进在同一事务完成。Profile 和复盘在 SQLite 事务外执行，进程在外部动作完成后、确认结果前退出时，同一档期可能再次执行。每个档期最多尝试 3 次，失败后分别等 15 秒、30 秒。一个档期结束后从当前时间计算下一次触发，停机跨过的中间档期会跳过。周期计划随团队删除，团队快照回滚不重放计划。

[API 请求和动作字段](reference.md#周期计划动作)
