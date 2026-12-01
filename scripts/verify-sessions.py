#!/usr/bin/env python3
"""Exercise built CLIs, a real daemon and child processes in isolated state.

Build with make build, then run python3 scripts/verify-sessions.py --bin-dir bin.
Real Codex conversation recall is covered by scripts/verify-native-sessions.py.
"""

import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--bin-dir", default="bin")
    args = parser.parse_args()
    binaries = Path(args.bin_dir).resolve()
    with tempfile.TemporaryDirectory(prefix="tw-session-", dir="/tmp") as temp:
        root = Path(temp)
        env = dict(os.environ, TEAM_WORKER_DATA_DIR=str(root / "data"),
                   TEAM_WORKER_SOCKET=str(root / "daemon.sock"),
                   TEAM_WORKER_NO_AUTOSTART="1", TEAM_WORKER_AGENT_NAME="operator",
                   TEAM_WORKER_USER="", ATTEMPT_LOG=str(root / "attempts"),
                   # Supervisors inherit the daemon's environment, so the gate is set before it starts.
                   TEAM_WORKER_START_BLOCKED_FILE=str(root / "provider-pending"))
        env.pop("TEAM_WORKER_RUN_ID", None)
        env.pop("TEAM_WORKER_AGENT_LEADER", None)
        log = (root / "daemon.log").open("a")
        daemon = None

        def cli(*arguments, check=True):
            result = subprocess.run([str(binaries / "team-worker"), "--json", *arguments],
                                    env=env, capture_output=True, text=True, timeout=20)
            if check and result.returncode:
                raise AssertionError(f"CLI failed ({result.returncode}): {result.stdout} {result.stderr}")
            return json.loads(result.stdout) if result.stdout.strip() else None

        def until(probe, timeout=10):
            deadline = time.monotonic() + timeout
            while time.monotonic() < deadline:
                if probe():
                    return
                time.sleep(0.05)
            raise AssertionError("timed out waiting for the expected process state")

        def start_daemon():
            process = subprocess.Popen([str(binaries / "team-workerd"), "--data-dir", env["TEAM_WORKER_DATA_DIR"]],
                                       env=env, stdout=log, stderr=log)
            until(lambda: process.poll() is not None or (root / "daemon.sock").exists())
            assert process.poll() is None, "daemon exited during startup"
            until(lambda: isinstance(cli("team", "discover", check=False), list))
            return process

        try:
            daemon = start_daemon()
            fake_dir = root / "fake"
            fake_dir.mkdir()
            fake = fake_dir / "codex"
            fake.write_text('''#!/bin/sh
printf '%s\\n' "$TEAM_WORKER_RUN_ID" >> "$ATTEMPT_LOG"
if [ "${PROOF_HOLD:-0}" = 1 ]; then
  trap 'exit 0' TERM INT
  while :; do sleep 1; done
fi
exit 7
''')
            fake.chmod(0o755)
            marker = root / "provider-pending"
            marker.touch()
            cli("team", "spawn-team", "--no-start", "proof")
            cli("spawn", "subprocess", "--team", "proof", "-n", "alice", "--cwd", str(root),
                "--keepalive", "--max-restarts", "2", "--restart-delay", "20ms", "--", str(fake))
            time.sleep(0.2)
            assert not (root / "attempts").exists(), "child started before provider setup completed"
            # Codex reports its session id only in its own files; save one as the
            # daemon would, so the keepalive retries have a session to resume.
            cli("session", "save", "proof", "--agent", "alice", "--client", "codex", "--session-id", "proof-session")
            marker.unlink()

            def attempts():
                return (root / "attempts").read_text().splitlines() if (root / "attempts").exists() else []

            until(lambda: len(attempts()) >= 3 and cli("agent", "list", "proof")[0]["status"] == "exited")
            run_ids = attempts()
            assert len(run_ids) == len(set(run_ids)) == 3, run_ids
            saved = cli("session", "show", "proof", "--agent", "alice")
            assert saved["sessionId"] == "proof-session", saved
            cli("agent", "resume", "proof", "alice", "--keepalive", "--env", "PROOF_HOLD=1")
            until(lambda: len(attempts()) == 4)
            stale = cli("lifecycle", "on-exit", "--team", "proof", "--agent", "alice", "--run-id", run_ids[0], "--code", "9")
            assert not stale["changed"], stale
            assert cli("agent", "list", "proof")[0]["status"] == "running"
            cli("agent", "stop", "proof", "alice")
            time.sleep(0.2)
            assert len(attempts()) == 4, "stopped agent restarted"
            current = cli("agent", "list", "proof")[0]
            assert current["stopRequested"] and current["status"] == "exited", current
            daemon.terminate()
            daemon.wait(timeout=10)
            daemon = start_daemon()
            restored = cli("session", "show", "proof", "--agent", "alice")
            assert restored["sessionId"] == saved["sessionId"], restored
            print("PASS: startup gate, real CLI/daemon, bounded retries, unique run ids, stale exit, stop intent, daemon restart", flush=True)

        finally:
            if daemon is not None and daemon.poll() is None:
                cli("team", "cleanup", "proof", "--force", check=False)
                daemon.terminate()
                try:
                    daemon.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    daemon.kill()
                    daemon.wait()
            log.close()


if __name__ == "__main__":
    main()
