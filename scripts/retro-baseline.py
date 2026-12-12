#!/usr/bin/env python3
"""Read two team-worker SQLite databases and print a six-part JSON baseline."""

import argparse
import json
import re
import sqlite3
from datetime import UTC, date, datetime, timedelta
from pathlib import Path


def rows(db, query, args):
    return [dict(row) for row in db.execute(query, args)]


def task_message_baseline(db, team, start, end, task_ids):
    pattern = re.compile(r"(?:\b(?:task|task_id)\s*[:#]?\s*|#)([\w.-]+)", re.IGNORECASE)
    output = {}
    pending = {}
    for row in db.execute(
        """SELECT body, created_at FROM events
           WHERE team=? AND kind='message' AND created_at>=? AND created_at<?
           ORDER BY created_at,id""",
        (team, start, end),
    ):
        try:
            message = json.loads(row["body"])
            at = datetime.fromisoformat(row["created_at"])
        except (ValueError, TypeError):
            continue
        if not isinstance(message, dict) or not isinstance(message.get("content"), str):
            continue
        sender, receiver = message.get("from"), message.get("to")
        if not sender or not receiver or sender == receiver:
            continue
        for task in task_ids.intersection(pattern.findall(message["content"])):
            result = output.setdefault(
                task, {"task_id": task, "messages": 0, "round_trips": 0}
            )
            result["messages"] += 1
            reversed_key = (task, receiver, sender)
            previous = pending.pop(reversed_key, None)
            if previous is None:
                pending.setdefault((task, sender, receiver), at)
            else:
                result["round_trips"] += 1
                result.setdefault(
                    "first_response_seconds", (at - previous).total_seconds()
                )
    return [output[task] for task in sorted(output)]


def baseline(data_dir, team, start, end):
    main = (data_dir / "team-worker.db").resolve().as_uri() + "?mode=ro"
    transcripts = (data_dir / "transcripts.db").resolve().as_uri() + "?mode=ro"
    db = sqlite3.connect(main, uri=True)
    try:
        db.row_factory = sqlite3.Row
        db.execute("ATTACH DATABASE ? AS conversation", (transcripts,))
        db.execute("PRAGMA query_only=ON")
        db.execute("BEGIN")
        window = (team, start, end)
        session_usage = rows(
            db,
            """WITH sessions AS (
                 SELECT team,agent,thread_id, COUNT(*) AS runs,
                        SUM((julianday(ended_at)-julianday(started_at))*86400) AS ended_run_seconds
                 FROM conversation.sessions
                 WHERE team=? AND (ended_at='' OR ended_at>=?) AND started_at<?
                 GROUP BY team,agent,thread_id
               )
               SELECT s.agent,s.thread_id,s.runs,s.ended_run_seconds,
                      c.model,c.input_tokens,c.output_tokens,c.cost_cents,
                      c.session_id IS NOT NULL AS matched_native_session
               FROM sessions s LEFT JOIN main.cost_events c
                 ON c.team=s.team AND c.agent=s.agent AND c.session_id=s.thread_id AND c.source='session'
               ORDER BY s.agent,s.thread_id""",
            window,
        )
        tasks = rows(
            db,
            """SELECT id AS task_id,owner,status,
                      COALESCE(json_extract(tracking,'$.kind'),'execution') AS kind,
                      json_extract(tracking,'$.supersededBy') AS superseded_by,
                      (julianday(started_at)-julianday(created_at))*86400 AS queue_seconds,
                      CASE WHEN status='completed' THEN
                          (julianday(updated_at)-julianday(started_at))*86400 END AS execution_estimate_seconds,
                      CASE WHEN status='completed' THEN
                          (julianday(updated_at)-julianday(created_at))*86400 END AS lead_estimate_seconds,
                      (SELECT COUNT(*) FROM task_deps d WHERE d.team=tasks.team AND d.task_id=tasks.id) AS blockers
               FROM tasks WHERE team=? AND updated_at>=? AND created_at<?
               ORDER BY created_at,id""",
            window,
        )
        task_counts = {}
        for task in tasks:
            status = task["status"]
            task_counts[status] = task_counts.get(status, 0) + 1
        execution_tasks = [t for t in tasks if t["kind"] != "goal"]
        runs = rows(
            db,
            """SELECT agent,run_id,thread_id,COUNT(DISTINCT NULLIF(turn_id,'')) AS turns,
                      SUM(role='tool') AS tools,SUM(kind='commandExecution') AS commands,
                      SUM(kind='fileChange') AS file_changes,
                      SUM(kind='contextCompaction') AS compactions,SUM(kind='steer') AS steers
               FROM conversation.messages WHERE team=? AND created_at>=? AND created_at<?
               GROUP BY agent,run_id,thread_id ORDER BY agent,run_id""",
            window,
        )
        commands = rows(
            db,
            """WITH commands AS (
                 SELECT json_extract(metadata,'$.command') AS command,run_id,turn_id,id,
                        COALESCE(json_extract(metadata,'$.outputBytes'),length(CAST(content AS BLOB))) AS bytes
                 FROM conversation.messages
                 WHERE team=? AND created_at>=? AND created_at<? AND kind='commandExecution'
                   AND json_valid(metadata)
               ), ranked AS (
                 SELECT *,COUNT(*) OVER(PARTITION BY command) AS calls,
                          SUM(bytes) OVER(PARTITION BY command) AS output_bytes,
                          ROW_NUMBER() OVER(PARTITION BY command ORDER BY id DESC) AS rn
                 FROM commands WHERE command IS NOT NULL AND command<>''
               )
               SELECT command,calls,output_bytes,run_id,turn_id FROM ranked
               WHERE rn=1 AND calls>1 ORDER BY calls DESC,output_bytes DESC,command LIMIT 20""",
            window,
        )
        checkpoints = rows(
            db,
            """WITH observations AS (
                 SELECT task_id,json_extract(body,'$.outcome') AS outcome,
                        json_extract(body,'$.completedAt') AS completed,
                        json_extract(body,'$.notifiedAt') AS notified,
                        json_extract(body,'$.acknowledgedAt') AS ack,
                        json_extract(body,'$.leaderAlertAt') AS leader_alert,
                        json_extract(body,'$.operatorAlertAt') AS operator_alert
                 FROM checkpoints WHERE team=? AND json_valid(body)
               )
               SELECT task_id,CASE WHEN completed>=?2 AND completed<?3 THEN outcome END AS outcome,
                      COALESCE(leader_alert>=?2 AND leader_alert<?3,0) AS leader_alert,
                      COALESCE(operator_alert>=?2 AND operator_alert<?3,0) AS operator_alert,
                      CASE WHEN ack>=?2 AND ack<?3 THEN (julianday(ack)-julianday(notified))*86400 END AS ack_seconds
               FROM observations WHERE (completed>=?2 AND completed<?3) OR (ack>=?2 AND ack<?3)
                   OR (leader_alert>=?2 AND leader_alert<?3) OR (operator_alert>=?2 AND operator_alert<?3)""",
            window,
        )
        outcomes = {}
        for checkpoint in checkpoints:
            outcome = checkpoint["outcome"]
            if outcome:
                outcomes[outcome] = outcomes.get(outcome, 0) + 1
        return {
            "team": team,
            "from_utc": start,
            "to_utc_exclusive": end,
            "session_usage": session_usage,
            "tasks": {
                "status_counts": task_counts,
                "superseded_share": (
                    sum(bool(t["superseded_by"]) for t in execution_tasks)
                    / len(execution_tasks)
                    if execution_tasks
                    else None
                ),
                "rows": tasks,
            },
            "runs": runs,
            "repeated_commands": commands,
            "checkpoints": {
                "outcomes": outcomes,
                "leader_alerts": sum(row["leader_alert"] for row in checkpoints),
                "operator_alerts": sum(row["operator_alert"] for row in checkpoints),
                "rows": checkpoints,
            },
            "task_messages": task_message_baseline(
                db, team, start, end, {t["task_id"] for t in tasks}
            ),
        }
    finally:
        db.close()


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--data-dir", required=True, type=Path)
    p.add_argument("--team", required=True)
    today = datetime.now(UTC).date()
    p.add_argument(
        "--from",
        dest="start",
        type=date.fromisoformat,
        default=today - timedelta(days=7),
    )
    p.add_argument("--to", dest="end", type=date.fromisoformat, default=today)
    args = p.parse_args()
    if args.start >= args.end:
        p.error("--from must precede --to")
    start, end = (d.isoformat() + "T00:00:00" for d in (args.start, args.end))
    result = baseline(args.data_dir, args.team, start, end)
    print(json.dumps(result, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
