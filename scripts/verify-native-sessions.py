#!/usr/bin/env python3
"""Verify native Codex conversation recall through team-worker's app-server backend.

Uses Codex's existing provider configuration and makes two model calls.
Example: python3 scripts/verify-native-sessions.py --client codex -- codex
Logs remain in an isolated temporary directory for inspection.
"""

import argparse
import json
import os
import secrets
import subprocess
import tempfile
import time
from pathlib import Path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin-dir", default="bin")
    parser.add_argument("--client", required=True, choices=("codex",))
    parser.add_argument("--timeout", type=float, default=120)
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    command = args.command
    if command[:1] == ["--"]:
        command = command[1:]
    if not command:
        parser.error("provide the native CLI command after --")
    binaries = Path(args.bin_dir).resolve()
    root = Path(tempfile.mkdtemp(prefix="tw-native-", dir="/tmp"))
    workspace = root / "workspace"
    workspace.mkdir()
    env = dict(
        os.environ,
        TEAM_WORKER_DATA_DIR=str(root / "data"),
        TEAM_WORKER_SOCKET=str(root / "daemon.sock"),
        TEAM_WORKER_SERVER_URL="",
        TEAM_WORKER_HTTP_ADDR="",
        TEAM_WORKER_NO_AUTOSTART="1",
        TEAM_WORKER_AGENT_NAME="operator",
        TEAM_WORKER_USER="",
    )
    for key in ("TEAM_WORKER_RUN_ID", "TEAM_WORKER_AGENT_LEADER"):
        env.pop(key, None)
    team = "native-proof"
    daemon = None

    def cli(*arguments, check=True):
        result = subprocess.run(
            [str(binaries / "team-worker"), "--json", *arguments],
            env=env,
            capture_output=True,
            text=True,
            timeout=20,
            check=False,
        )
        if check and result.returncode:
            raise AssertionError(f"CLI failed: {result.stdout} {result.stderr}")
        return json.loads(result.stdout) if result.stdout.strip() else None

    def wait_reply(previous_run=None):
        deadline = time.monotonic() + args.timeout
        while time.monotonic() < deadline:
            records = cli("agent", "list", team)
            if records and records[0]["runId"] != previous_run:
                record = records[0]
                assert record["status"] == "running", (
                    f"app-server exited; inspect {record['target']}"
                )
                items = cli("agent", "transcript", team, "leader", "-n", "100")[
                    "messages"
                ]
                current = [item for item in items if item["runId"] == record["runId"]]
                replies = [item for item in current if item["kind"] == "agentMessage"]
                if replies and record.get("activity") == "waiting":
                    assert not any(item["role"] == "tool" for item in current), (
                        "unexpected tool use"
                    )
                    return (
                        record,
                        replies[-1]["content"].strip(),
                        replies[-1]["threadId"],
                    )
            time.sleep(0.1)
        raise AssertionError(f"app-server reply timed out; inspect {root}")

    try:
        with (root / "daemon.log").open("w") as log:
            daemon = subprocess.Popen(
                [
                    str(binaries / "team-workerd"),
                    "--data-dir",
                    env["TEAM_WORKER_DATA_DIR"],
                ],
                env=env,
                stdout=log,
                stderr=log,
            )
        deadline = time.monotonic() + 10
        while not (root / "daemon.sock").exists():
            assert daemon.poll() is None and time.monotonic() < deadline, (
                "daemon failed to start"
            )
            time.sleep(0.05)
        codeword = "RECALL-" + secrets.token_hex(8).upper()
        task = f"Remember this codeword for our conversation: {codeword}. Reply with only that codeword. Do not use any tools or send messages."
        cli(
            "spawn",
            "--team",
            team,
            "-n",
            "leader",
            "--cwd",
            str(workspace),
            "--no-skip-permissions",
            "--task",
            task,
            "--",
            *command,
        )
        first, answer, thread = wait_reply()
        assert answer == codeword, f"initial reply mismatch; inspect {first['target']}"
        saved = cli("session", "show", team, "--agent", "leader")
        assert saved["sessionId"] == thread, "saved id differs from native thread id"
        print(
            f"PASS ({args.client}): initial reply and exact session id; logs: {root}",
            flush=True,
        )
        cli(
            "agent",
            "resume",
            team,
            "leader",
            "--replace",
            "--task",
            "What was the codeword from our previous conversation? Reply with only that codeword. Do not use any tools or send messages.",
        )
        second, answer, thread = wait_reply(previous_run=first["runId"])
        after = cli("session", "show", team, "--agent", "leader")
        assert saved["sessionId"] == after["sessionId"] == thread, (
            "resume changed the session id"
        )
        assert answer == codeword, f"recall mismatch; inspect {second['target']}"
        print(
            f"PASS ({args.client}): team-worker resume, same session, new run id, exact recall without tools",
            flush=True,
        )
    finally:
        if daemon is not None and daemon.poll() is None:
            try:
                cli("team", "cleanup", team, "--force", check=False)
            finally:
                daemon.terminate()
                try:
                    daemon.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    daemon.kill()
                    daemon.wait()
        print(f"Evidence: {root}", flush=True)


if __name__ == "__main__":
    main()
