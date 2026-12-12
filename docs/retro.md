# 团队复盘

## 先读基线

在 daemon 所在机器上，用两个现有 SQLite 库生成基线。脚本以只读模式打开数据库，输出 JSON。日期按 UTC，截止日不包含在内。

```bash
python3 scripts/retro-baseline.py --data-dir '<数据目录>' --team demo \
  --from 2026-01-01 --to 2026-01-08 > baseline.json
```

基线包含原生会话用量、任务时长和状态、run 的轮次与工具计数、重复命令、检查点结果和消息往返。会话用量按团队、成员和 Codex thread ID 匹配，续接同一 thread 的多个 run 只显示一次累计会话用量。会话未匹配时 token 字段为空。旧任务执行时间用最后一次更新时间估算。消息往返只统计明确写出 `task <id>` 或 `#<id>` 且发送方向相反的消息。

## 让日报每天运行

```bash
team-worker schedule create demo daily-retro --cron '15 8 * * *' \
  --timezone Asia/Shanghai --action retro
team-worker retro show demo 2026-01-07
```

计划按配置的时区复盘前一个完整日。用 `team-worker retro run demo --timezone Asia/Shanghai --day 2026-01-07` 生成指定日期的报告。Markdown 写入 daemon 数据目录的 `retro/<团队>/<日期>.md`，Leader 收件箱收到报告位置和建议。同一团队、日期只生成一个报告，重试会恢复文件并避免重复通知。建议包含命令样例、run 和 turn ID 时，可用成员的 run 回放查看上下文。

## 让团队验证改动

1. 成员用已有的 `plan submit` 提交计划，写明现状、改动、验收指标和回滚方式。Leader 用 `plan approve` 记录决定。涉及提示词或模板的改动由人批后执行。
2. 操作员应用改动后登记指标目标。以下例子表示在基线之后降低已单独归因任务的平均输入 token，并要求基线与对比报告各有至少 5 个样本。

   ```bash
   team-worker retro record demo --plan '<已批准计划 ID>' \
     --baseline 2026-01-07 --applied 2026-01-08 \
     --metric input_tokens_per_linked_task --target 8000 --min-samples 5 \
     --change '收短 Worker 指令中的重复条款' --rollback '恢复上一个已验证的指令版本'
   ```

3. 首个采用同一时区且样本足够的完整后续日报会给出 `target_met` 或 `rollback_required`。需要回滚时按登记的方式恢复，并用 `team-worker retro rollback demo <变更 ID> --evidence '<恢复后的验证证据>'` 关掉记录。`team-worker retro changes demo` 可查看当前状态。若用两个团队或两个 profile 灰度，对比同一窗口的日报并保持任务与验收标准相同。

## 口径与自动动作

- daemon 在任务更新成功时记下成员当前的 run 和 turn。轮次只匹配一个任务时计入该任务。多任务共享的用量和无任务归属的用量单列。旧会话的累计 token 保留在基线里，任务 token 从新增的 app-server 用量通知开始累计。
- 轮次用量取通知的增量。续接旧 thread 不把旧会话累计量计入新 run。日报含完成任务的耗时分位数、由进展记录得到的等待时间、可归因 token、工具调用及输出字节、重新领取、验收失败、检查点告警和催办。只有确实上报了美元金额时显示每上报美元的任务数。提示词固定 token 尚无独立计量。工具结果按记录到的原始输出计字节，旧数据只提供已落库字节数。
- run 退出时在 `transcripts.db` 写入 `run_stats`。日报按日读取对话中的明细，包含当日仍运行的进程。日报会与同一时区的上一日已发布报告比较。
- 重复命令、长轮次和频繁催办是复盘线索。每份日报最多给三条建议。模型候选来自每个模型至少五个已完成任务的可归因用量，建议先用同种任务和验收规则做对照。
- 可用 `team-worker task update demo <任务 ID> --fallback-owner alice` 为未领取任务预设一次候补。连续两次催办后，daemon 只改派仍未领取、从首次催办起未更新、无阻塞或有效检查点，且候补仍在运行的任务。已领取、等待中和无候补的任务继续走 Leader 升级流程。
