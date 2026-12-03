#!/usr/bin/env python3
"""Exercise built CLIs, a real daemon and child processes in isolated state.

Build with make build, then run python3 scripts/verify-sessions.py --bin-dir bin.
Real Codex conversation recall is covered by scripts/verify-native-sessions.py.
"""

import argparse
import http.client
import json
import os
import socket
import subprocess
import tempfile
import time
from pathlib import Path


class UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("localhost", timeout=5)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(str(self.path))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--bin-dir", default="bin")
    args = parser.parse_args()
    binaries = Path(args.bin_dir).resolve()
    with tempfile.TemporaryDirectory(prefix="tw-session-", dir="/tmp") as temp:
        root = Path(temp)
        env = dict(
            os.environ,
            TEAM_WORKER_DATA_DIR=str(root / "data"),
            TEAM_WORKER_SOCKET=str(root / "daemon.sock"),
            TEAM_WORKER_NO_AUTOSTART="1",
            TEAM_WORKER_AGENT_NAME="operator",
            TEAM_WORKER_USER="",
            ATTEMPT_LOG=str(root / "attempts"),
        )
        env.pop("TEAM_WORKER_RUN_ID", None)
        env.pop("TEAM_WORKER_AGENT_LEADER", None)
        log = (root / "daemon.log").open("a")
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
                raise AssertionError(
                    f"CLI failed ({result.returncode}): {result.stdout} {result.stderr}"
                )
            return json.loads(result.stdout) if result.stdout.strip() else None

        def until(probe, timeout=10):
            deadline = time.monotonic() + timeout
            while time.monotonic() < deadline:
                if probe():
                    return
                time.sleep(0.05)
            raise AssertionError("timed out waiting for the expected process state")

        def start_daemon():
            process = subprocess.Popen(
                [
                    str(binaries / "team-workerd"),
                    "--data-dir",
                    env["TEAM_WORKER_DATA_DIR"],
                ],
                env=env,
                stdout=log,
                stderr=log,
            )
            until(lambda: process.poll() is not None or (root / "daemon.sock").exists())
            assert process.poll() is None, "daemon exited during startup"
            until(lambda: isinstance(cli("team", "discover", check=False), list))
            return process

        try:
            daemon = start_daemon()
            fake_dir = root / "fake"
            fake_dir.mkdir()
            fake = fake_dir / "codex"
            fake.write_text("""#!/usr/bin/env python3
import json, os, sys, time

for line in sys.stdin:
    request = json.loads(line)
    if "id" not in request:
        continue
    method = request["method"]
    result = {}
    if method in ("thread/start", "thread/resume"):
        thread = request["params"].get("threadId", "proof-session")
        with open(os.environ["ATTEMPT_LOG"], "a") as log:
            print(os.environ["TEAM_WORKER_RUN_ID"], thread, file=log)
        result = {"thread": {"id": thread}}
    elif method == "turn/start":
        result = {"turn": {"id": "turn", "status": "inProgress"}}
    print(json.dumps({"id": request["id"], "result": result}), flush=True)
    if method == "turn/start" and os.getenv("PROOF_HOLD") != "1":
        time.sleep(0.2)
        sys.exit(7)
""")
            fake.chmod(0o755)
            cli("team", "spawn-team", "--no-start", "proof")
            cli(
                "spawn",
                "--team",
                "proof",
                "-n",
                "alice",
                "--cwd",
                str(root),
                "--keepalive",
                "--max-restarts",
                "2",
                "--restart-delay",
                "20ms",
                "--",
                str(fake),
            )

            def attempts():
                return (
                    (root / "attempts").read_text().splitlines()
                    if (root / "attempts").exists()
                    else []
                )

            try:
                until(
                    lambda: (
                        len(attempts()) >= 3
                        and cli("agent", "list", "proof")[0]["status"] == "exited"
                    )
                )
            except AssertionError as exc:
                agents = cli("agent", "list", "proof")
                raise AssertionError(
                    f"{exc}: attempts={attempts()}, agents={agents}\n"
                    f"{(root / 'daemon.log').read_text()[-6000:]}"
                ) from exc
            runs = [line.split() for line in attempts()]
            run_ids = [run_id for run_id, _ in runs]
            assert len(run_ids) == len(set(run_ids)) == 3, runs
            assert {thread for _, thread in runs} == {"proof-session"}, runs
            saved = cli("session", "show", "proof", "--agent", "alice")
            assert saved["sessionId"] == "proof-session", saved
            cli(
                "agent",
                "resume",
                "proof",
                "alice",
                "--keepalive",
                "--env",
                "PROOF_HOLD=1",
            )
            until(lambda: len(attempts()) == 4)
            conn = UnixHTTPConnection(root / "daemon.sock")
            try:
                conn.request(
                    "POST",
                    f"/v1/teams/proof/agents/alice/exit?run_id={run_ids[0]}&code=9",
                    body="{}",
                    headers={"Content-Type": "application/json"},
                )
                response = conn.getresponse()
                assert response.status == 200, response.read()
                stale = json.load(response)
            finally:
                conn.close()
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
            print(
                "PASS: app-server, bounded retries, exact session, unique run ids, stale exit, stop intent, daemon restart",
                flush=True,
            )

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
