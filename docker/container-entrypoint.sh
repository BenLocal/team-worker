#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$HOME/.codex/skills" "$TEAM_WORKER_DATA_DIR"
# Earlier images linked a team-worker skill here; agents now get the protocol in
# their first prompt, so drop that link. Skills the user installed stay.
link="$HOME/.codex/skills/team-worker"
if [[ $(readlink "$link" 2>/dev/null) == /opt/team-worker/skills/team-worker ]]; then rm -f "$link"; fi
# Keep credentials and CLI state in the persistent home volume.
if [[ ${1:-} != start ]]; then
    exec "$@"
fi
shift
if ! git rev-parse --show-toplevel >/dev/null 2>&1; then
    echo "Error: $PWD must be a Git repository; run git init on the host and make a commit." >&2
    exit 1
fi
if ! git rev-parse --verify HEAD >/dev/null 2>&1; then
    echo 'Error: the Git repository has no commits yet; make one on the host first.' >&2
    exit 1
fi
workspace=$(git rev-parse --show-toplevel)
cd "$workspace"
# Apply the file on every start, including docker start on an existing container.
team-worker-ops magpie "${TEAM_WORKER_PROVIDERS_FILE:-/etc/team-worker/providers.yaml}"
# Keep the browser sign-in stable on the same home volume.
key_file="$HOME/.config/magpie/web.key"
mkdir -p "$(dirname "$key_file")"
if [[ ! -s $key_file ]]; then
    (umask 077; python3 -c 'import secrets; print(secrets.token_hex(32))' > "$key_file")
fi
export MAGPIE_WEB_KEY
MAGPIE_WEB_KEY=$(cat "$key_file")
export MAGPIE_WEB_URL="${TEAM_WORKER_WEB_URL:-http://localhost:${TEAM_WORKER_WEB_PORT:-8080}}/magpie"
pids=()
watchdog_pid=
desktop_pid=
cleanup() {
    trap - EXIT
    if [[ -n $watchdog_pid ]]; then kill "$watchdog_pid" 2>/dev/null || true; fi
    # Otherwise wait below blocks on the restart loop until the container is killed.
    if [[ -n $desktop_pid ]]; then kill "$desktop_pid" 2>/dev/null || true; fi
    kill "${pids[@]}" 2>/dev/null || true
    wait || true
}
trap cleanup EXIT
trap 'exit 143' TERM
trap 'exit 130' INT
magpie_pid=
if [[ ${TEAM_WORKER_DIND:-0} != 1 ]]; then
    magpie web --addr 127.0.0.1:3430 --no-open &
    magpie_pid=$!
    pids+=("$magpie_pid")
    # systemd mode runs team-worker-desktop.service instead. The desktop is
    # optional, so it stays out of the services that stop the container.
    if [[ ${TEAM_WORKER_DESKTOP:-0} == 1 ]]; then
        # The loop stops its current desktop when it is told to stop.
        (
            child=
            trap 'if [[ -n $child ]]; then kill "$child" 2>/dev/null; fi; exit 0' TERM
            while true; do
                team-worker-desktop &
                child=$!
                wait "$child" || true
                child=
                sleep 3
            done
        ) &
        desktop_pid=$!
    fi
fi
ready=false
for ((i=0; i<150; i++)); do
    if magpie healthcheck >/dev/null 2>&1; then ready=true; break; fi
    if [[ -n $magpie_pid ]] && ! kill -0 "$magpie_pid" 2>/dev/null; then break; fi
    sleep 0.2
done
if [[ $ready != true ]]; then echo 'Magpie failed to start.' >&2; exit 1; fi
team-worker-ops plugins \
    "${TEAM_WORKER_PLUGIN_FILE:-/etc/team-worker/plugin.yaml}"
# Privacy masking is on by default; a failure is reported and retried next start.
team-worker-ops masking || echo 'Magpie privacy masking could not be turned on; retrying on the next start.' >&2
# Apply Magpie Library environment variables and optional 0600 secret files
# before skills sync so private Git credentials are already in place.
team-worker-ops env \
    "${TEAM_WORKER_ENV_CONFIG_FILE:-/etc/team-worker/env.yaml}"
team-worker-ops skills \
    "${TEAM_WORKER_SKILLS_FILE:-/etc/team-worker/skills.yaml}"
team-worker-ops mcp \
    "${TEAM_WORKER_MCP_FILE:-/etc/team-worker/mcp.yaml}"
team-worker-ops prompt \
    "${TEAM_WORKER_PROMPT_FILE:-/etc/team-worker/prompt.yaml}"
# team-workerd starts on the first CLI call, configured by the image's
# environment: the HTTP API, the web board Nginx publishes under
# /team-worker/ and its header links. Whichever process makes that call
# starts the same daemon, so none can take the data directory with another
# setup; if the daemon stops, the next CLI call starts it again. It starts
# after the skills, MCP servers and prompts are in place because it resumes
# the agents the last shutdown left running, in every team, as it starts.
# Supervised agents wait for the provider marker, the daemon's included.
export TEAM_WORKER_START_BLOCKED_FILE=/tmp/team-worker-provider-pending
export TEAM_WORKER_BOARD_LINKS="${TEAM_WORKER_BOARD_LINKS:-Magpie=/magpie/}"
if ! env -u TEAM_WORKER_NO_AUTOSTART team-worker team discover >/dev/null; then
    echo 'team-workerd failed to start; see team-workerd.out in the data directory.' >&2
    exit 1
fi
# Waits for the daemon's own restore and reports what it resumed.
team-worker agent restore || echo 'warning: restoring the agents failed; see team-workerd.log in the data directory.' >&2
# Keep team-workerd alive if it crashes unexpectedly while the container runs.
(
    while sleep 15; do
        if ! TEAM_WORKER_NO_AUTOSTART=1 team-worker config health >/dev/null 2>&1; then
            echo 'warning: team-workerd became unhealthy; restarting daemon and restoring agents' >&2
            env -u TEAM_WORKER_NO_AUTOSTART team-worker team discover >/dev/null 2>&1 || true
            team-worker agent restore >/dev/null 2>&1 || true
        fi
    done
) &
watchdog_pid=$!
# Signing in to Magpie with the board session is opt-in; Nginx includes the
# snippet when enabled.
rm -rf /tmp/team-worker-nginx && mkdir -p /tmp/team-worker-nginx
if [[ ${TEAM_WORKER_MAGPIE_SESSION_LOGIN:-0} == 1 ]]; then
    cp /etc/nginx/nginx-magpie-session.conf /tmp/team-worker-nginx/magpie-session.conf
fi
nginx -c /etc/nginx/team-worker.conf -g 'daemon off;' &
pids+=($!)
ready=false
for ((i=0; i<50; i++)); do
    if curl --noproxy '*' -fsS --max-time 1 http://127.0.0.1:8080/team-worker/ >/dev/null 2>&1; then
        ready=true; break
    fi
    sleep 0.2
done
if [[ $ready != true ]]; then echo 'The Web board failed to start.' >&2; exit 1; fi
# Detaching tmux keeps agents alive; a failed Web service stops the container.
set +e
wait -n "${pids[@]}"
status=$?
set -e
if [[ $status == 0 ]]; then status=1; fi
exit "$status"
