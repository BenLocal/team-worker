#!/usr/bin/env bash
set -euo pipefail
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
IMAGE=${TEAM_WORKER_IMAGE:-team-worker-local:latest}
NAME=${TEAM_WORKER_CONTAINER:-team-worker}
usage() {
    cat <<'HELP'
用法：
  ./team-worker.sh build                     构建镜像
  ./team-worker.sh bins                      编译 team-worker、team-workerd、team-worker-ops 到二进制目录
  ./team-worker.sh start [项目目录]          启动容器；上次在运行的 Agent 由 team-workerd 自动续接
  ./team-worker.sh shell                     进入容器 Bash（可运行 codex 登录、team-worker 命令）
  ./team-worker.sh web                       显示两个 Web 界面地址
  ./team-worker.sh magpie [参数...]           运行 Magpie CLI（无参数进入 TUI）
  ./team-worker.sh restart                   重启容器（替换二进制后用它生效）
  ./team-worker.sh stop                      停止并删除容器，保留 home 卷和项目
可选环境变量：TEAM_WORKER_IMAGE、TEAM_WORKER_CONTAINER、TEAM_WORKER_ENV_FILE
Web 端口：TEAM_WORKER_WEB_PORT（默认 8080）；TEAM_WORKER_WEB_BIND（默认 127.0.0.1）
访问地址：TEAM_WORKER_WEB_URL（例如 http://192.0.2.10:8080，无末尾斜线）
二进制：TEAM_WORKER_BIN_DIR（默认仓库的 bin/docker；目录里有 team-worker 时只读挂载并优先使用）
配置目录：TEAM_WORKER_CONFIG_DIR（默认 docker/magpie-config；含 config.yaml，可选 gitconfig）
统一配置：TEAM_WORKER_CONFIG_FILE（宿主机 config.yaml 路径；也可单独挂载 TEAM_WORKER_PROVIDERS_FILE 等分文件覆盖对应段）
容器内 Docker：TEAM_WORKER_DIND=1（需要 privileged，使用独立数据卷）
代理：通过 TEAM_WORKER_ENV_FILE 传入 MIRROR_HTTP_PROXY 或 HTTP_PROXY、HTTPS_PROXY、NO_PROXY
构建代理：build 时设置 HTTP_PROXY、HTTPS_PROXY（指向 127.0.0.1 时自动用 --network host）
镜像源：GOPROXY（宿主机编译）、DEBIAN_MIRROR、NPM_REGISTRY、PIP_INDEX_URL、BUN_DOWNLOAD_BASE、PLAYWRIGHT_DOWNLOAD_HOST
构建版本（默认值见 Dockerfile）：CODEX_VERSION、BUN_VERSION、MAGPIE_VERSION、PLAYWRIGHT_VERSION、DOCKER_VERSION、AGENT_DESKTOP_VERSION
HELP
}
command -v docker >/dev/null || { echo '请先安装 Docker。' >&2; exit 1; }
BIN_DIR=${TEAM_WORKER_BIN_DIR:-$ROOT/../bin/docker}
CONFIG_DIR=${TEAM_WORKER_CONFIG_DIR:-$ROOT/magpie-config}
build_bins() {
    # Static Linux binaries, so the host build runs in the Debian image.
    mkdir -p "$BIN_DIR"
    bin_dir=$(cd -- "$BIN_DIR" && pwd)
    # The board page is not committed; team-worker embeds the fresh build.
    if [[ -n ${NPM_REGISTRY:-} ]]; then export npm_config_registry=$NPM_REGISTRY; fi
    make -C "$ROOT/.." web
    (cd "$ROOT/.." && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags='-s -w' -o "$bin_dir/" ./cmd/...)
    (cd "$ROOT/ops" && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags='-s -w' -o "$bin_dir/team-worker-ops" .)
    ls -l "$bin_dir"
}
action=${1:-help}
shift || true
case "$action" in
    build)
        # Docker's predefined proxy build args stay out of the layer cache, so
        # switching the proxy does not rebuild finished layers.
        build_options=()
        for var in HTTP_PROXY HTTPS_PROXY NO_PROXY http_proxy https_proxy no_proxy; do
            if [[ -n ${!var:-} ]]; then build_options+=(--build-arg "$var=${!var}"); fi
        done
        # A proxy on the host's loopback is only reachable from the host network.
        if [[ ${HTTP_PROXY:-}${HTTPS_PROXY:-}${http_proxy:-}${https_proxy:-} =~ (127\.0\.0\.1|localhost) ]]; then
            build_options+=(--network host)
        fi
        # team-worker is compiled on the host and only packaged by the image.
        build_bins
        # Versions and mirrors default in the Dockerfile; only variables set
        # here override them, so a version is kept in one place.
        for var in DEBIAN_MIRROR NPM_REGISTRY PIP_INDEX_URL BUN_DOWNLOAD_BASE PLAYWRIGHT_DOWNLOAD_HOST \
            CODEX_VERSION BUN_VERSION PLAYWRIGHT_VERSION \
            DOCKER_VERSION MAGPIE_VERSION AGENT_DESKTOP_VERSION; do
            if [[ -n ${!var:-} ]]; then build_options+=(--build-arg "$var=${!var}"); fi
        done
        docker build -f "$ROOT/Dockerfile" ${build_options[@]+"${build_options[@]}"} \
            --build-context "bins=$(cd -- "$BIN_DIR" && pwd)" -t "$IMAGE" "$ROOT/.."
        ;;
    bins)
        build_bins
        ;;
    start)
        project=$(cd -- "${1:-.}" && pwd)
        if docker container inspect "$NAME" >/dev/null 2>&1; then
            echo "容器 $NAME 已存在。请用 shell，或 stop 后重新 start。" >&2
            exit 1
        fi
        docker image inspect "$IMAGE" >/dev/null 2>&1 || "$ROOT/team-worker.sh" build
        options=()
        if [[ -n ${TEAM_WORKER_ENV_FILE:-} ]]; then
            options+=(--env-file "$TEAM_WORKER_ENV_FILE")
        fi
        if [[ -x $BIN_DIR/team-worker && -x $BIN_DIR/team-workerd && -x $BIN_DIR/team-worker-ops ]]; then
            options+=(--mount "type=bind,source=$(cd -- "$BIN_DIR" && pwd),target=/opt/team-worker/bin,readonly")
        fi
        has_providers_cfg=false
        if [[ -n ${TEAM_WORKER_CONFIG_FILE:-} ]]; then
            config_file=$(realpath -- "$TEAM_WORKER_CONFIG_FILE")
            [[ -f $config_file ]] || { echo 'config.yaml 文件不存在。' >&2; exit 1; }
            options+=(--mount "type=bind,source=$config_file,target=/etc/team-worker/config.yaml,readonly")
            has_providers_cfg=true
        elif [[ -f $CONFIG_DIR/config.yaml ]]; then
            options+=(--mount "type=bind,source=$(realpath -- "$CONFIG_DIR/config.yaml"),target=/etc/team-worker/config.yaml,readonly")
            has_providers_cfg=true
        fi
        # Backwards-compatible standalone YAML overrides; each explicit TEAM_WORKER_*_FILE
        # must exist, while files in CONFIG_DIR are mounted if present.
        for pair in \
            "providers:TEAM_WORKER_PROVIDERS_FILE" \
            "skills:TEAM_WORKER_SKILLS_FILE" \
            "mcp:TEAM_WORKER_MCP_FILE" \
            "env:TEAM_WORKER_ENV_CONFIG_FILE" \
            "plugin:TEAM_WORKER_PLUGIN_FILE" \
            "prompt:TEAM_WORKER_PROMPT_FILE"; do
            name=${pair%%:*}
            var=${pair#*:}
            if [[ -n ${!var:-} ]]; then
                file=$(realpath -- "${!var}")
                [[ -f $file ]] || { echo "$name.yaml 文件不存在。" >&2; exit 1; }
                options+=(--mount "type=bind,source=$file,target=/etc/team-worker/$name.yaml,readonly")
                if [[ $name == providers ]]; then has_providers_cfg=true; fi
            elif [[ -f $CONFIG_DIR/$name.yaml ]]; then
                options+=(--mount "type=bind,source=$(realpath -- "$CONFIG_DIR/$name.yaml"),target=/etc/team-worker/$name.yaml,readonly")
                if [[ $name == providers ]]; then has_providers_cfg=true; fi
            fi
        done
        if [[ $has_providers_cfg != true ]]; then
            echo '未找到 config.yaml 或 providers.yaml。' >&2
            exit 1
        fi
        if [[ -f $CONFIG_DIR/gitconfig ]]; then
            options+=(--mount "type=bind,source=$(realpath -- "$CONFIG_DIR/gitconfig"),target=/etc/gitconfig,readonly")
        fi
        init_options=(--init)
        if [[ ${TEAM_WORKER_DIND:-0} == 1 ]]; then
            init_options=(--init=false)
            options+=(--privileged --user root -e TEAM_WORKER_DIND=1 \
                --cgroupns=private --stop-signal SIGRTMIN+3 --stop-timeout 60 \
                --tmpfs /run --tmpfs /tmp:mode=1777 \
                --mount "type=volume,source=${NAME}-docker,target=/var/lib/docker")
        fi
        for var in TEAM_WORKER_WEB_URL \
            TEAM_WORKER_API_KEY TEAM_WORKER_HTTP_ADDR \
            TEAM_WORKER_MAGPIE_SESSION_LOGIN TEAM_WORKER_DESKTOP \
            MIRROR_HTTP_PROXY HTTP_PROXY HTTPS_PROXY NO_PROXY http_proxy https_proxy no_proxy ALL_PROXY all_proxy; do
            if [[ -n ${!var:-} ]]; then options+=(-e "$var"); fi
        done
        docker run -d "${init_options[@]}" --name "$NAME" \
            --restart unless-stopped \
            -p "${TEAM_WORKER_WEB_BIND:-127.0.0.1}:${TEAM_WORKER_WEB_PORT:-8080}:8080" \
            -e "TEAM_WORKER_WEB_PORT=${TEAM_WORKER_WEB_PORT:-8080}" \
            --mount "type=bind,source=$project,target=/workspace" \
            --mount "type=volume,source=${NAME}-home,target=/home/node" \
            ${options[@]+"${options[@]}"} "$IMAGE" start >/dev/null
        # Wait until the entrypoint has the Web board up, or report its error.
        ready=false
        for ((i=0; i<600; i++)); do
            if docker exec --user node "$NAME" curl --noproxy '*' -fsS --max-time 1 \
                http://127.0.0.1:8080/team-worker/ >/dev/null 2>&1; then
                ready=true; break
            fi
            if [[ $(docker inspect -f '{{.State.Running}}' "$NAME") != true ]]; then break; fi
            sleep 0.5
        done
        if [[ $ready != true ]]; then docker logs "$NAME"; exit 1; fi
        echo "已启动 ${NAME}；./team-worker.sh web 查看地址，./team-worker.sh shell 里用 team-worker team spawn-team 创建团队。"
        ;;
    shell) exec docker exec --user node -it "$NAME" bash ;;
    web)
        docker exec --user node "$NAME" python3 -c '
import json, os, subprocess
from urllib.parse import quote
base = os.environ.get("TEAM_WORKER_WEB_URL") or "http://localhost:" + os.environ.get("TEAM_WORKER_WEB_PORT", "8080")
key = json.loads(subprocess.check_output(["team-worker", "--json", "key", "show"], env=dict(os.environ, TEAM_WORKER_SERVER_URL="")))["key"]
print("team-worker: " + base + "/team-worker/?k=" + quote(key, safe=""))
print("Magpie:      " + base + "/magpie/")
'
        ;;
    magpie)
        if [[ $# == 0 ]]; then set -- tui; fi
        if [[ -t 0 && -t 1 ]]; then exec docker exec --user node -it "$NAME" magpie "$@"; fi
        exec docker exec --user node -i "$NAME" magpie "$@"
        ;;
    restart) docker restart "$NAME" ;;
    stop) docker rm -f "$NAME" ;;
    help|-h|--help) usage ;;
    *) usage >&2; exit 1 ;;
esac
