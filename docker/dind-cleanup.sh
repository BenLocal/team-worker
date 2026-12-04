#!/usr/bin/env bash
# Periodic cleanup worker for the container's inner DinD daemon.
# Removes stale test containers, old unused images, build cache, and unused
# volumes while preserving anything labeled team-worker.keep=true.
set -euo pipefail

export DOCKER_HOST="${DOCKER_HOST:-unix:///var/run/docker.sock}"

dry_run=0
if [[ ${1:-} == "--dry-run" ]]; then
    dry_run=1
fi

if [[ ${TEAM_WORKER_DIND_CLEANUP:-1} == "0" ]]; then
    echo "dind-cleanup: disabled via TEAM_WORKER_DIND_CLEANUP=0"
    exit 0
fi

if ! command -v docker >/dev/null 2>&1 || ! docker info >/dev/null 2>&1; then
    echo "dind-cleanup: inner docker daemon not running, skipping"
    exit 0
fi

stopped_ttl_hours="${TEAM_WORKER_DIND_STOPPED_TTL_HOURS:-24}"
running_ttl_days="${TEAM_WORKER_DIND_RUNNING_TTL_DAYS:-7}"
image_ttl_hours="${TEAM_WORKER_DIND_IMAGE_TTL_HOURS:-168}"
prune_volumes="${TEAM_WORKER_DIND_PRUNE_VOLUMES:-1}"

echo "dind-cleanup: starting (dry_run=${dry_run}, stopped_ttl=${stopped_ttl_hours}h, running_ttl=${running_ttl_days}d, image_ttl=${image_ttl_hours}h, prune_volumes=${prune_volumes})"

python3 - "$dry_run" "$stopped_ttl_hours" "$running_ttl_days" <<'PY'
import datetime
import json
import re
import subprocess
import sys

dry_run = sys.argv[1] == "1"
stopped_ttl = datetime.timedelta(hours=float(sys.argv[2]))
running_ttl = datetime.timedelta(days=float(sys.argv[3]))

ids = subprocess.check_output(["docker", "ps", "-aq"], text=True).split()
if not ids:
    print("dind-cleanup: no inner containers found")
    sys.exit(0)

items = json.loads(subprocess.check_output(["docker", "inspect", *ids], text=True))
now = datetime.datetime.now(datetime.timezone.utc)

def parse_ts(raw: str) -> datetime.datetime:
    # Truncate sub-microsecond precision if Docker emits 9-digit nanoseconds.
    m = re.match(r"^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$", raw.strip())
    if not m:
        return now
    base, frac, tz = m.groups()
    if frac:
        frac = (frac + "000000")[:6]
        iso = f"{base}.{frac}{tz}"
    else:
        iso = f"{base}{tz}"
    return datetime.datetime.fromisoformat(iso.replace("Z", "+00:00"))

removed = 0
kept = 0
for item in items:
    cid = item.get("Id", "")[:12]
    name = item.get("Name", "").lstrip("/")
    labels = (item.get("Config") or {}).get("Labels") or {}
    if str(labels.get("team-worker.keep", "")).lower() == "true":
        print(f"dind-cleanup: keep {name} ({cid}) label=team-worker.keep")
        kept += 1
        continue
    state = (item.get("State") or {}).get("Status", "")
    created = parse_ts(item.get("Created", ""))
    age = now - created
    is_running = state in ("running", "restarting", "paused")
    limit = running_ttl if is_running else stopped_ttl
    if age < limit:
        kept += 1
        continue
    age_h = age.total_seconds() / 3600.0
    if dry_run:
        print(f"dind-cleanup: [dry-run] would remove {name} ({cid}) state={state} age={age_h:.1f}h")
    else:
        print(f"dind-cleanup: removing {name} ({cid}) state={state} age={age_h:.1f}h")
        subprocess.run(["docker", "rm", "-f", item["Id"]], check=False, stdout=subprocess.DEVNULL)
    removed += 1

print(f"dind-cleanup: containers removed={removed} kept={kept}")
PY

if [[ $dry_run == 1 ]]; then
    echo "dind-cleanup: [dry-run] would prune images/builder older than ${image_ttl_hours}h and unused volumes"
    exit 0
fi

docker image prune -af --filter "until=${image_ttl_hours}h" --filter "label!=team-worker.keep=true" || true
docker builder prune -af --filter "until=${image_ttl_hours}h" || true
if [[ $prune_volumes == "1" ]]; then
    docker volume prune -af --filter "label!=team-worker.keep=true" || true
fi
docker network prune -f --filter "label!=team-worker.keep=true" || true

echo "dind-cleanup: completed; current disk usage:"
docker system df || true
