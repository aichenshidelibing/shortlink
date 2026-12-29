#!/usr/bin/env bash
set -e
umask 077

RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'; BLUE='\033[0;34m'; NC='\033[0m'
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"
ENV_FILE="${SHORTLINK_ENV_FILE:-.env}"
CONFIG_FILE="${SHORTLINK_CONFIG_FILE:-configs/config.yaml}"
SKIP_IMAGE_PULLS="${SHORTLINK_SKIP_IMAGE_PULLS:-false}"
SKIP_DOCKER_MIRROR="${SHORTLINK_SKIP_DOCKER_MIRROR:-false}"

# ── Registry mirrors ──
DOCKER_MIRRORS=(
    "https://docker.m.daocloud.io"
    "https://dockerhub.timeweb.cloud"
    "https://docker.1ms.run"
    "https://docker.xuanyuan.me"
)

sanitize() { echo "$1" | tr -cd '[:alnum:]._-'; }

validate_port() {
    local p="$1"
    [[ "$p" =~ ^[0-9]+$ ]] && [ "$p" -ge 1 ] && [ "$p" -le 65535 ]
}

detect_compose() {
    if docker compose version >/dev/null 2>&1; then
        COMPOSE_CMD="docker compose"
        return 0
    fi
    echo -e "${RED}Docker Compose 未安装或不可用，请安装 Compose v2 插件后重试${NC}"
    echo "  apt-get install docker-compose-v2"
    exit 1
}

ensure_buildx() {
    local minimum_version="${SHORTLINK_MIN_BUILDX_VERSION:-0.17.0}"
    local detected_version=""
    local plugin_dir="${SHORTLINK_BUILDX_PLUGIN_DIR:-/usr/local/lib/docker/cli-plugins}"
    local official_version="${SHORTLINK_BUILDX_VERSION:-0.17.0}"
    local -a elevate=() packages=(docker-buildx-plugin docker-buildx) install_args=(install -y)
    local manager="" package

    buildx_version() {
        local output
        output="$(docker buildx version 2>/dev/null)" || return 1
        if [[ "$output" =~ ([0-9]+)\.([0-9]+)\.([0-9]+) ]]; then
            printf '%s.%s.%s\n' "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}"
            return 0
        fi
        return 1
    }

    version_at_least() {
        local current="$1" required="$2"
        local c_major c_minor c_patch r_major r_minor r_patch
        IFS=. read -r c_major c_minor c_patch <<<"$current"
        IFS=. read -r r_major r_minor r_patch <<<"$required"
        [[ "$c_major" =~ ^[0-9]+$ && "$c_minor" =~ ^[0-9]+$ && "$c_patch" =~ ^[0-9]+$ ]] || return 1
        [[ "$r_major" =~ ^[0-9]+$ && "$r_minor" =~ ^[0-9]+$ && "$r_patch" =~ ^[0-9]+$ ]] || return 1
        (( c_major > r_major ||
           (c_major == r_major && c_minor > r_minor) ||
           (c_major == r_major && c_minor == r_minor && c_patch >= r_patch) ))
    }

    if detected_version="$(buildx_version)" && version_at_least "$detected_version" "$minimum_version"; then
        return 0
    fi
    if [ -n "$detected_version" ]; then
        echo -e "${YELLOW}>>> Docker Buildx 版本 ${detected_version} 过低，需要 ${minimum_version} 或更高，尝试自动升级...${NC}"
    else
        echo -e "${YELLOW}>>> Docker Buildx 不可用，尝试自动安装...${NC}"
    fi
    if [ "$(id -u)" != "0" ]; then
        if command -v sudo >/dev/null 2>&1; then
            elevate=(sudo)
        else
            echo -e "${RED}自动安装 Buildx 需要 root 权限；请以 root 运行脚本，或安装并授权 sudo 后重试${NC}" >&2
            return 1
        fi
    fi

    if command -v apt-get >/dev/null 2>&1; then
        manager=apt-get
        install_args=(install -y --no-remove --no-install-recommends)
        if command -v dpkg-query >/dev/null 2>&1 && \
            [ "$(dpkg-query -W -f='${Status}' docker.io 2>/dev/null)" = "install ok installed" ]; then
            packages=(docker-buildx docker-buildx-plugin)
        fi
        if ! "${elevate[@]}" apt-get update; then
            echo -e "${YELLOW}⚠ 软件包索引更新失败，将继续尝试使用现有索引安装 Buildx${NC}" >&2
        fi
    elif command -v dnf >/dev/null 2>&1; then
        manager=dnf
    elif command -v yum >/dev/null 2>&1; then
        manager=yum
    else
        echo -e "${YELLOW}未找到支持的包管理器（apt-get / dnf / yum）${NC}" >&2
    fi

    if [ -n "$manager" ]; then
        for package in "${packages[@]}"; do
            echo -e "${BLUE}>>> 使用 ${manager} 安装 ${package} ...${NC}"
            if "${elevate[@]}" "$manager" "${install_args[@]}" "$package" && \
                detected_version="$(buildx_version)" && version_at_least "$detected_version" "$minimum_version"; then
                echo -e "${GREEN}✓ Docker Buildx 已安装并通过检查${NC}"
                return 0
            fi
        done
    fi

    echo -e "${BLUE}>>> 尝试从 Docker 官方 Buildx 发布包安装 ${official_version} ...${NC}"
    local os arch url temporary
    os="$(uname -s 2>/dev/null | tr '[:upper:]' '[:lower:]')"
    arch="$(uname -m 2>/dev/null)"
    case "$arch" in
        x86_64|amd64) arch=amd64 ;;
        aarch64|arm64) arch=arm64 ;;
        armv7l|armv7) arch=arm-v7 ;;
        armv6l|armv6) arch=arm-v6 ;;
        ppc64le) arch=ppc64le ;;
        s390x) arch=s390x ;;
        *) arch="" ;;
    esac
    if [ "$os" = linux ] && [ -n "$arch" ] && command -v curl >/dev/null 2>&1; then
        temporary="$(mktemp)"
        url="https://github.com/docker/buildx/releases/download/v${official_version}/buildx-v${official_version}.linux-${arch}"
        if curl -fsSL "$url" -o "$temporary"; then
            if "${elevate[@]}" mkdir -p "$plugin_dir" && \
                "${elevate[@]}" install -m 0755 "$temporary" "$plugin_dir/docker-buildx"; then
                detected_version="$(buildx_version)" || true
                if [ -n "$detected_version" ] && version_at_least "$detected_version" "$minimum_version"; then
                    rm -f "$temporary"
                    echo -e "${GREEN}✓ Docker Buildx ${detected_version} 已安装并通过检查${NC}"
                    return 0
                fi
            fi
        fi
        rm -f "$temporary"
    fi
    {
        echo -e "${RED}Docker Buildx 自动安装或升级失败，已在写入配置和启动服务前停止${NC}"
        echo "请按 Docker 的安装来源安装对应插件（非 root 用户需加 sudo）："
        echo "  Docker 官方 APT 仓库: apt-get update && apt-get install -y docker-buildx-plugin"
        echo "  Debian/Ubuntu 发行版仓库: apt-get update && apt-get install -y docker-buildx"
        echo "  Docker 官方 RPM 仓库: dnf install -y docker-buildx-plugin"
        echo "确认 docker buildx version 至少为 ${minimum_version} 后，重新运行 bash deploy.sh。"
    } >&2
    return 1
}

ensure_docker() {
    if command -v docker >/dev/null 2>&1; then
        detect_compose
        return 0
    fi

    echo -e "${YELLOW}Docker 未安装，尝试自动安装...${NC}"
    if command -v snap >/dev/null 2>&1 && sudo snap install docker 2>/dev/null; then
        echo -e "${GREEN}✓ Docker 已通过 snap 安装${NC}"
        detect_compose
        return 0
    fi
    if command -v apt-get >/dev/null 2>&1 && sudo apt-get update -qq && sudo apt-get install -y -qq docker.io docker-compose-v2 docker-buildx 2>/dev/null; then
        echo -e "${GREEN}✓ Docker 已通过 apt 安装${NC}"
        detect_compose
        return 0
    fi
    if command -v curl >/dev/null 2>&1 && curl -fsSL https://get.docker.com | sudo sh 2>/dev/null; then
        echo -e "${GREEN}✓ Docker 已通过官方脚本安装${NC}"
        detect_compose
        return 0
    fi

    echo -e "${RED}无法自动安装 Docker，请手动安装后重试${NC}"
    echo "  curl -fsSL https://get.docker.com | sudo sh"
    exit 1
}

configure_mirror() {
    local dj="/etc/docker/daemon.json" mirrors_json
    mirrors_json=$(printf '%s\n' "${DOCKER_MIRRORS[@]}" | python3 -c 'import json,sys; print(json.dumps([line.strip() for line in sys.stdin if line.strip()]))')

    echo -e "${YELLOW}>>> 配置 Docker 镜像加速...${NC}"
    if [ -w "$dj" ] || [ -w "$(dirname "$dj")" ] 2>/dev/null; then
        sudo mkdir -p /etc/docker 2>/dev/null || true
        MIRRORS_JSON="$mirrors_json" DJ="$dj" python3 - <<'PY' | sudo tee "$dj" >/dev/null 2>&1 && \
            echo -e "${GREEN}✓ 镜像加速已配置${NC}" && \
            sudo systemctl restart docker 2>/dev/null || true
import json, os
from pathlib import Path

path = Path(os.environ['DJ'])
try:
    data = json.loads(path.read_text()) if path.exists() and path.read_text().strip() else {}
except Exception:
    data = {}
if not isinstance(data, dict):
    data = {}
data['registry-mirrors'] = json.loads(os.environ['MIRRORS_JSON'])
print(json.dumps(data, indent=2, ensure_ascii=False))
PY
    else
        echo -e "${YELLOW}⚠ 无权限配置镜像加速（非 root），跳过${NC}"
    fi
}

pull_retry() {
    local img="$1" max=3 delay=5
    echo -ne "${BLUE}拉取 ${img} ...${NC}"
    for ((i=1; i<=max; i++)); do
        if docker pull "$img" 2>/dev/null; then
            echo -e " ${GREEN}✓${NC}"
            return 0
        fi
        [ $i -lt $max ] && sleep $delay && delay=$((delay*2))
    done
    echo -e " ${RED}✗${NC}"
    return 1
}

pull_images() {
    echo -e "${YELLOW}>>> 预拉取基础镜像...${NC}"
    local ok=true
    for img in "golang:1.26.5-alpine3.24" "alpine:3.24" "mysql:8.4" "redis:8.8.0-alpine"; do
        pull_retry "$img" || ok=false
    done
    $ok || echo -e "${YELLOW}部分镜像拉取失败，构建时会自动重试${NC}"
    echo ""
}

genkey() { openssl rand -base64 32 2>/dev/null || head -c32 /dev/urandom | base64 | tr -d '\n'; }
gencode() { printf '%06d' "$((10#$(od -An -N3 -tu4 /dev/urandom 2>/dev/null | tr -d ' ') % 1000000))"; }
random_port() {
    local p
    while true; do
        p=$((20000 + $(od -An -N2 -tu2 /dev/urandom 2>/dev/null | tr -d ' ') % 40000))
        if ! ss -ltn 2>/dev/null | grep -qE ":${p}[[:space:]]"; then
            echo "$p"
            return 0
        fi
    done
}

ask() {
    local text="$1" def="$2" is_secret="${3:-false}"
    [ -n "$def" ] && text="${text} [默认: ${def}]"
    text="${text}: "
    local val
    if [ "$is_secret" = "true" ]; then
        read -rs -p "$text" val; echo "" >&2
    else
        read -r -p "$text" val
    fi
    [ -z "$val" ] && val="$def"
    echo "$val"
}

ask_yes_no() {
    local text="$1" def="${2:-n}" ans
    while true; do
        ans=$(ask "$text (y/n)" "$def")
        case "${ans,,}" in
            y|yes) return 0 ;;
            n|no) return 1 ;;
            *) echo -e "${RED}请输入 y 或 n${NC}" ;;
        esac
    done
}

urlencode() {
    local s="$1" out="" i c hex
    for ((i=0; i<${#s}; i++)); do
        c=${s:i:1}
        case "$c" in
            [a-zA-Z0-9.~_-]) out+="$c" ;;
            *) printf -v hex '%%%02X' "'$c"; out+="$hex" ;;
        esac
    done
    echo "$out"
}

send_feishu() {
    local webhook="$1" secret="$2" msg="$3" timestamp sign payload
    timestamp=$(date +%s)
    sign=""
    if [ -n "$secret" ]; then
        local sign_key
        sign_key=$(printf '%s\n%s' "$timestamp" "$secret")
        sign=$(printf '' | openssl dgst -sha256 -hmac "$sign_key" -binary | base64 | tr -d '\n')
    fi
    payload=$(printf '{"timestamp":%s,"sign":"%s","msg_type":"text","content":{"text":"%s"}}' "$timestamp" "$sign" "$(json_escape "$msg")")
    curl -fsS -X POST "$webhook" -H 'Content-Type: application/json' -d "$payload" >/dev/null
}

send_telegram() {
    local token="$1" chat="$2" msg="$3" payload
    payload=$(printf '{"chat_id":"%s","text":"%s","parse_mode":"HTML"}' "$(json_escape "$chat")" "$(json_escape "$msg")")
    curl -fsS -X POST "https://api.telegram.org/bot${token}/sendMessage" -H 'Content-Type: application/json' -d "$payload" >/dev/null
}

send_dingtalk() {
    local webhook="$1" secret="$2" msg="$3" url timestamp sign payload
    url="$webhook"
    if [ -n "$secret" ]; then
        timestamp=$(date +%s%3N)
        sign=$(printf '%s\n%s' "$timestamp" "$secret" | openssl dgst -sha256 -hmac "$secret" -binary | base64 | tr -d '\n')
        url="${webhook}&timestamp=${timestamp}&sign=$(urlencode "$sign")"
    fi
    payload=$(printf '{"msgtype":"text","text":{"content":"%s"}}' "$(json_escape "$msg")")
    curl -fsS -X POST "$url" -H 'Content-Type: application/json' -d "$payload" >/dev/null
}

send_wecom() {
    local webhook="$1" msg="$2" payload
    payload=$(printf '{"msgtype":"text","text":{"content":"%s"}}' "$(json_escape "$msg")")
    curl -fsS -X POST "$webhook" -H 'Content-Type: application/json' -d "$payload" >/dev/null
}

send_bark() {
    local key="$1" endpoint="$2" msg="$3"
    [ -z "$endpoint" ] && endpoint="https://api.day.app"
    endpoint="${endpoint%/}"
    curl -fsS "${endpoint}/$(urlencode "$key")/$(urlencode "$msg")" >/dev/null
}

send_discord() {
    local webhook="$1" msg="$2" payload
    payload=$(printf '{"content":"%s"}' "$(json_escape "$msg")")
    curl -fsS -X POST "$webhook" -H 'Content-Type: application/json' -d "$payload" >/dev/null
}

send_webhook() {
    local webhook="$1" secret="$2" msg="$3" payload
    payload=$(printf '{"text":"%s"}' "$(json_escape "$msg")")
    if [ -n "$secret" ]; then
        curl -fsS -X POST "$webhook" -H 'Content-Type: application/json' -H "X-Webhook-Secret: ${secret}" -d "$payload" >/dev/null
    else
        curl -fsS -X POST "$webhook" -H 'Content-Type: application/json' -d "$payload" >/dev/null
    fi
}

send_email() {
    local host="$1" port="$2" user="$3" pass="$4" from="$5" to="$6" msg="$7"
    command -v python3 >/dev/null || { echo "需要 python3 才能测试邮件渠道" >&2; return 1; }
    EMAIL_HOST="$host" EMAIL_PORT="${port:-587}" EMAIL_USER="$user" EMAIL_PASS="$pass" EMAIL_FROM="$from" EMAIL_TO="$to" EMAIL_MSG="$msg" python3 - <<'PY'
import os, smtplib
from email.message import EmailMessage
msg = EmailMessage()
msg['Subject'] = '【Shortlink】部署通知测试'
msg['From'] = os.environ['EMAIL_FROM']
msg['To'] = os.environ['EMAIL_TO']
msg.set_content(os.environ['EMAIL_MSG'])
with smtplib.SMTP(os.environ['EMAIL_HOST'], int(os.environ.get('EMAIL_PORT') or '587'), timeout=15) as s:
    s.starttls()
    user = os.environ.get('EMAIL_USER') or ''
    if user:
        s.login(user, os.environ.get('EMAIL_PASS') or '')
    s.send_message(msg)
PY
}

json_escape() {
    local s="$1"
    s=${s//\\/\\\\}; s=${s//\"/\\\"}; s=${s//$'\n'/\\n}; s=${s//$'\r'/}
    echo "$s"
}

dotenv_quote() {
    local s="$1"
    s=${s//$'\r'/}
    s=${s//\\/\\\\}; s=${s//\"/\\\"}; s=${s//\$/\\$}; s=${s//\`/\\\`}; s=${s//$'\n'/\\n}
    printf '"%s"' "$s"
}

yaml_quote() {
    local s="$1"
    s=${s//$'\r'/}
    s=${s//\\/\\\\}; s=${s//\"/\\\"}; s=${s//$'\n'/\\n}
    printf '"%s"' "$s"
}

write_env_var() { printf '%s=%s\n' "$1" "$(dotenv_quote "$2")"; }
write_env_raw() { printf '%s=%s\n' "$1" "$2"; }

compose() {
    $COMPOSE_CMD --env-file "$ENV_FILE" "$@"
}

load_existing_env() {
    local file="$1" line key val
    [ -f "$file" ] || return 0
    while IFS= read -r line || [ -n "$line" ]; do
        line=${line%$'\r'}
        [[ "$line" =~ ^[[:space:]]*$ ]] && continue
        [[ "$line" =~ ^[[:space:]]*# ]] && continue
        [[ "$line" == *=* ]] || continue
        key=${line%%=*}
        val=${line#*=}
        key=$(sanitize "$key")
        case "$key" in
            COMPOSE_PROJECT_NAME|CONTAINER_PREFIX|ADMIN_USERNAME|ADMIN_PASSWORD|ENCRYPTION_KEY|ADMIN_SESSION_SECRET|SERVER_PORT|SERVER_MODE|HTTP_BIND|HTTP_PORT|DB_USER|DB_PASSWORD|DB_NAME|DB_ROOT_PASSWORD|REDIS_PASSWORD|HASHIDS_SALT|SNOWFLAKE_WORKER_ID|SNOWFLAKE_DATACENTER_ID|CAPTCHA_ENABLED|CAPTCHA_PROVIDER|CAPTCHA_MODE|CAPTCHA_NORMAL_PROVIDER|CAPTCHA_ESCALATION_PROVIDER|CAPTCHA_FAILURE_THRESHOLD|CAPTCHA_RISK_WINDOW_SECONDS|CAP_SITE_KEY|CAP_SECRET_KEY|CAP_VERIFY_URL|CAP_API_ENDPOINT|CAP_ADMIN_KEY|CAP_HTTP_BIND|CAP_HTTP_PORT|CAP_INTERNAL_URL|FEISHU_ENABLED|FEISHU_WEBHOOK|FEISHU_SECRET|TELEGRAM_ENABLED|TELEGRAM_BOT_TOKEN|TELEGRAM_CHAT_ID|DINGTALK_ENABLED|DINGTALK_WEBHOOK|DINGTALK_SECRET|WECOM_ENABLED|WECOM_WEBHOOK|BARK_ENABLED|BARK_KEY|BARK_ENDPOINT|DISCORD_ENABLED|DISCORD_WEBHOOK|EMAIL_ENABLED|EMAIL_HOST|EMAIL_PORT|EMAIL_USER|EMAIL_PASS|EMAIL_FROM|EMAIL_TO|WEBHOOK_ENABLED|WEBHOOK_URL|WEBHOOK_SECRET)
                ;;
            *) continue ;;
        esac
        if [[ "$val" == \"*\" && "$val" == *\" ]]; then
            val=${val:1:${#val}-2}
            val=${val//\\n/$'\n'}; val=${val//\\\"/\"}; val=${val//\\\$/\$}; val=${val//\\\`/\`}; val=${val//\\\\/\\}
        fi
        printf -v "$key" '%s' "$val"
    done < "$file"
}

compose_project_name() {
    if [ -n "${COMPOSE_PROJECT_NAME:-}" ]; then
        printf '%s' "$COMPOSE_PROJECT_NAME"
    else
        printf '%s' "$(basename "$SCRIPT_DIR")" | tr '[:upper:]' '[:lower:]' | tr -c 'a-z0-9_-' '_'
    fi
}

mysql_data_volume_name() {
    printf '%s_mysql-data' "$(compose_project_name)"
}

mysql_data_volume_exists() {
    docker volume inspect "$(mysql_data_volume_name)" >/dev/null 2>&1
}

print_db_volume_password_help() {
    local vol
    vol="$(mysql_data_volume_name)"
    echo -e "${RED}检测到已有 MySQL 数据卷: ${vol}${NC}"
    echo -e "${YELLOW}MySQL 官方镜像只在首次初始化空数据卷时应用 MYSQL_USER / MYSQL_PASSWORD / MYSQL_ROOT_PASSWORD。${NC}"
    echo -e "${YELLOW}如果已有数据卷却重新生成数据库密码，应用会出现 Access denied for user。${NC}"
    echo ""
    echo "处理方式："
    echo "  1) 保留数据：找回原来的 .env，并确保 DB_PASSWORD 和 DB_ROOT_PASSWORD 是旧数据卷初始化时的值。"
    echo "  2) 不保留数据：执行 ${COMPOSE_CMD} down -v 删除旧数据卷后重新运行本脚本。"
    echo "  3) 只重置数据库：docker volume rm ${vol} 后重新运行本脚本。"
}

require_db_passwords_for_existing_volume() {
    mysql_data_volume_exists || return 0
    if [ -z "${DB_PASSWORD:-}" ] || [ -z "${DB_ROOT_PASSWORD:-}" ]; then
        print_db_volume_password_help
        echo ""
        echo -e "${RED}为避免生成新密码导致旧数据库无法登录，部署已停止。${NC}"
        exit 1
    fi
}

wait_for_app_ready() {
    local logs probe_host="${HTTP_BIND:-127.0.0.1}"
    if [ -z "$probe_host" ] || [ "$probe_host" = "0.0.0.0" ]; then
        probe_host="127.0.0.1"
    fi
    echo -e "${YELLOW}>>> 等待应用启动并检查数据库连接 (${probe_host}:${PORT})...${NC}"
    for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
        if curl -fsS "http://${probe_host}:${PORT}/api/config" >/dev/null 2>&1; then
            echo -e "${GREEN}✓ 应用已就绪${NC}"
            return 0
        fi
        logs="$(compose logs --no-color --tail=80 app 2>/dev/null || true)"
        if printf '%s' "$logs" | grep -q 'Access denied for user'; then
            print_db_volume_password_help
            echo ""
            echo -e "${RED}应用连接数据库失败：当前 .env 中的数据库账号/密码与已有 MySQL 数据卷不匹配。${NC}"
            exit 1
        fi
        sleep 2
    done
    echo -e "${RED}应用未在预期时间内就绪，最近日志如下：${NC}"
    compose logs --no-color --tail=120 app 2>/dev/null || true
    exit 1
}

# ── SafeLine (雷池 WAF) network detection & reachability probe ──
validate_ipv4() {
    local ip="$1" a b c d
    [[ "$ip" =~ ^([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})$ ]] || return 1
    a="${BASH_REMATCH[1]}"; b="${BASH_REMATCH[2]}"; c="${BASH_REMATCH[3]}"; d="${BASH_REMATCH[4]}"
    (( a <= 255 && b <= 255 && c <= 255 && d <= 255 ))
}

is_safeline_invalid_ip() {
    local ip="$1"
    [ -z "$ip" ] && return 0
    case "$ip" in
        0.0.0.0|127.*|::|::1|169.254.*) return 0 ;;
    esac
    return 1
}

host_can_bind_ipv4() {
    local ip="$1"
    validate_ipv4 "$ip" || return 1
    python3 - "$ip" <<'PY' >/dev/null 2>&1
import socket, sys
ip = sys.argv[1]
s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
try:
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind((ip, 0))
    s.listen(1)
finally:
    s.close()
PY
}

detect_safeline_container() {
    local names name
    names="$(docker ps --format '{{.Names}}' 2>/dev/null || true)"
    [ -n "$names" ] || return 1
    while IFS= read -r name; do
        [ -n "$name" ] || continue
        if [[ "${name,,}" == *"safeline"* && "${name,,}" == *"tengine"* ]]; then
            printf '%s\n' "$name"
            return 0
        fi
    done <<< "$names"
    while IFS= read -r name; do
        [ -n "$name" ] || continue
        if [[ "${name,,}" == *"safeline"* ]]; then
            printf '%s\n' "$name"
            return 0
        fi
    done <<< "$names"
    return 1
}

collect_safeline_candidate_ips() {
    local container="${1:-}" raw="" net host_ips=""
    if [ -n "$container" ]; then
        raw+="$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.Gateway}} {{end}}' "$container" 2>/dev/null || true) "
    fi
    while IFS= read -r net; do
        [ -n "$net" ] || continue
        if [[ "${net,,}" == *"safeline"* ]]; then
            raw+="$(docker network inspect --format '{{range .IPAM.Config}}{{.Gateway}} {{end}}' "$net" 2>/dev/null || true) "
        fi
    done < <(docker network ls --format '{{.Name}}' 2>/dev/null || true)

    raw+="$(docker network inspect --format '{{range .IPAM.Config}}{{.Gateway}} {{end}}' bridge 2>/dev/null || true) "
    if command -v ip >/dev/null 2>&1; then
        host_ips="$(ip -4 -o addr show scope global 2>/dev/null | awk '{print $4}' | cut -d/ -f1 || true)"
    elif command -v hostname >/dev/null 2>&1; then
        host_ips="$(hostname -I 2>/dev/null || true)"
    fi

    RAW_CANDIDATES="$raw" HOST_IPS="$host_ips" python3 - <<'PY'
import ipaddress, os

seen = []
def add(token):
    token = token.strip()
    if not token:
        return
    try:
        addr = ipaddress.IPv4Address(token)
    except ValueError:
        return
    if addr.is_loopback or addr.is_unspecified or addr.is_link_local or addr.is_multicast:
        return
    s = str(addr)
    if s not in seen:
        seen.append(s)

# 1. SafeLine / Docker bridge gateways first (highest priority)
for tok in os.environ.get("RAW_CANDIDATES", "").split():
    add(tok)

# 2. Private host IPs (172.16-31.*, 10.*, 192.168.*) before public IPs
priv, pub = [], []
for tok in os.environ.get("HOST_IPS", "").split():
    try:
        addr = ipaddress.IPv4Address(tok.strip())
    except ValueError:
        continue
    if addr.is_loopback or addr.is_unspecified or addr.is_link_local or addr.is_multicast:
        continue
    (priv if addr.is_private else pub).append(str(addr))

for s in priv + pub:
    add(s)

for s in seen:
    print(s)
PY
}

probe_safeline_ip() {
    local container="$1" ip="$2"
    [ -n "$container" ] || return 1
    is_safeline_invalid_ip "$ip" && return 1
    host_can_bind_ipv4 "$ip" || return 1

    local nonce port_file probe_pid port resp=""
    nonce="$(gencode)$(gencode)"
    port_file="$(mktemp)"

    python3 - "$ip" "$nonce" "$port_file" <<'PY' >/dev/null 2>&1 &
import socket, sys

ip, nonce, port_file = sys.argv[1], sys.argv[2], sys.argv[3]
srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
srv.settimeout(6.0)
try:
    srv.bind((ip, 0))
    port = srv.getsockname()[1]
    srv.listen(2)
    with open(port_file, "w") as f:
        f.write(str(port))
    try:
        conn, _ = srv.accept()
        with conn:
            conn.settimeout(2.0)
            try:
                conn.recv(256)
            except Exception:
                pass
            body = f"SHORTLINK_SAFELINE_OK:{nonce}\n".encode()
            resp = (
                b"HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n"
                + f"Content-Length: {len(body)}\r\nConnection: close\r\n\r\n".encode()
                + body
            )
            conn.sendall(resp)
    except socket.timeout:
        pass
finally:
    srv.close()
PY
    probe_pid=$!

    port=""
    for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
        if [ -s "$port_file" ]; then
            port="$(cat "$port_file" 2>/dev/null || true)"
            break
        fi
        sleep 0.1
    done
    rm -f "$port_file"

    if ! validate_port "$port"; then
        kill "$probe_pid" 2>/dev/null || true
        wait "$probe_pid" 2>/dev/null || true
        return 1
    fi

    # Probe from inside the SafeLine container using whichever tool exists.
    resp="$(docker exec "$container" sh -c '
ip="$1"; port="$2"
if command -v curl >/dev/null 2>&1; then
    curl -fsS --connect-timeout 2 --max-time 3 "http://${ip}:${port}/" 2>/dev/null && exit 0
fi
if command -v wget >/dev/null 2>&1; then
    wget -qO- -T 3 "http://${ip}:${port}/" 2>/dev/null && exit 0
fi
if command -v bash >/dev/null 2>&1; then
    bash -c "exec 3<>/dev/tcp/${ip}/${port} && printf \"GET / HTTP/1.0\r\n\r\n\" >&3 && cat <&3" 2>/dev/null && exit 0
fi
if command -v python3 >/dev/null 2>&1; then
    python3 -c "import urllib.request,sys; print(urllib.request.urlopen(f\"http://{sys.argv[1]}:{sys.argv[2]}/\", timeout=3).read().decode())" "$ip" "$port" 2>/dev/null && exit 0
fi
if command -v nc >/dev/null 2>&1; then
    printf "GET / HTTP/1.0\r\n\r\n" | nc -w 3 "$ip" "$port" 2>/dev/null && exit 0
fi
exit 1
' -- "$ip" "$port" 2>/dev/null || true)"

    kill "$probe_pid" 2>/dev/null || true
    wait "$probe_pid" 2>/dev/null || true

    [[ "$resp" == *"SHORTLINK_SAFELINE_OK:${nonce}"* ]]
}

# Finds an IP that the host can listen on AND SafeLine can reach.
# Exit codes:
#   0 = live-verified reachable from SafeLine container and bindable on host
#   2 = bindable host/bridge candidate found, but live container probe did not pass
#   1 = no usable candidate IP found
find_safeline_listen_ip() {
    local container="${1:-}" ip fallback=""
    if [ -z "$container" ]; then
        container="$(detect_safeline_container || true)"
    fi
    while IFS= read -r ip; do
        [ -n "$ip" ] || continue
        is_safeline_invalid_ip "$ip" && continue
        if ! host_can_bind_ipv4 "$ip"; then
            continue
        fi
        [ -z "$fallback" ] && fallback="$ip"
        if [ -n "$container" ]; then
            if probe_safeline_ip "$container" "$ip"; then
                printf '%s\n' "$ip"
                return 0
            fi
        fi
    done < <(collect_safeline_candidate_ips "$container")

    if [ -n "$fallback" ]; then
        printf '%s\n' "$fallback"
        return 2
    fi
    return 1
}

configure_http_bind() {
    local safeline_container="" detected_ip="" probe_rc=1 mode_default="1" mode="" custom_ip=""
    SAFELINE_MODE=false
    SAFELINE_CONTAINER=""

    safeline_container="$(detect_safeline_container || true)"
    if [ -n "$safeline_container" ]; then
        SAFELINE_CONTAINER="$safeline_container"
        echo -e "${BLUE}>>> 检测到正在运行的雷池 (SafeLine) 容器: ${safeline_container}${NC}"
        mode_default="2"
    elif [ -n "${HTTP_BIND:-}" ] && ! is_safeline_invalid_ip "$HTTP_BIND"; then
        mode_default="2"
    fi

    echo ""
    echo -e "${YELLOW}>>> 服务监听地址配置 (HTTP_BIND)${NC}"
    echo "  1) 本机回环 127.0.0.1（默认，适合本机 Nginx / Caddy 反代）"
    echo "  2) 雷池 WAF (SafeLine) 模式（自动探测雷池容器可访问且本机可监听的网桥/内网 IP，避开 127.0.0.1 / 0.0.0.0）"
    echo "  3) 自定义监听 IP（手动指定本机网卡 IP）"

    while true; do
        mode="$(ask "请选择监听模式 [1-3]" "$mode_default")"
        case "$mode" in
            1)
                HTTP_BIND="127.0.0.1"
                SAFELINE_MODE=false
                echo -e "${GREEN}✓ 将监听回环地址 127.0.0.1:${PORT}${NC}"
                return 0
                ;;
            2)
                SAFELINE_MODE=true
                echo -e "${YELLOW}>>> 正在检测雷池可访问且本机可监听的 IP ...${NC}"
                set +e
                detected_ip="$(find_safeline_listen_ip "$safeline_container")"
                probe_rc=$?
                set -e

                if [ "$probe_rc" -eq 0 ] && [ -n "$detected_ip" ]; then
                    echo -e "${GREEN}✓ 双向连通性实测通过：雷池容器 (${safeline_container}) 可直接访问 ${detected_ip}，且本机可监听该 IP${NC}"
                elif [ "$probe_rc" -eq 2 ] && [ -n "$detected_ip" ]; then
                    echo -e "${YELLOW}⚠ 已找到本机可监听的候选 IP: ${detected_ip}，但未从雷池容器完成实时连通验证${NC}"
                    echo -e "${YELLOW}  如果宿主机启用了 UFW / firewalld，请确保放行来自 Docker/雷池网桥到 ${detected_ip}:${PORT} 的流量。${NC}"
                else
                    echo -e "${YELLOW}⚠ 未自动发现可用网桥/内网 IP，请手动输入雷池可访问的宿主机内网 IP（不能是 127.0.0.1 或 0.0.0.0）${NC}"
                    detected_ip=""
                fi

                while true; do
                    custom_ip="$(ask "雷池上游监听 IP（禁止 127.0.0.1 / 0.0.0.0）" "${detected_ip:-${HTTP_BIND:-}}")"
                    custom_ip="$(sanitize "$custom_ip")"
                    if ! validate_ipv4 "$custom_ip"; then
                        echo -e "${RED}无效的 IPv4 地址，请重新输入${NC}"
                        continue
                    fi
                    if is_safeline_invalid_ip "$custom_ip"; then
                        echo -e "${RED}雷池容器无法通过 ${custom_ip} 访问宿主机服务，请输入网桥或内网 IP（如 172.30.0.1 / 172.22.222.1 / 172.17.0.1）${NC}"
                        continue
                    fi
                    if ! host_can_bind_ipv4 "$custom_ip"; then
                        echo -e "${RED}本机无法监听 ${custom_ip}（不是本机活跃网卡地址），请重新输入${NC}"
                        continue
                    fi
                    if [ -n "$safeline_container" ] && [ "$custom_ip" != "$detected_ip" ]; then
                        if probe_safeline_ip "$safeline_container" "$custom_ip"; then
                            echo -e "${GREEN}✓ 双向连通性实测通过：雷池容器可直接访问 ${custom_ip}${NC}"
                        else
                            echo -e "${YELLOW}⚠ 暂未测通雷池容器到 ${custom_ip} 的连接（可能是防火墙拦截），仍将使用该可监听地址${NC}"
                        fi
                    fi
                    HTTP_BIND="$custom_ip"
                    echo -e "${GREEN}✓ 雷池模式已配置监听 ${HTTP_BIND}:${PORT}${NC}"
                    return 0
                done
                ;;
            3)
                SAFELINE_MODE=false
                while true; do
                    custom_ip="$(ask "请输入监听 IPv4 地址" "${HTTP_BIND:-127.0.0.1}")"
                    custom_ip="$(sanitize "$custom_ip")"
                    if ! validate_ipv4 "$custom_ip"; then
                        echo -e "${RED}无效的 IPv4 地址${NC}"
                        continue
                    fi
                    if [ "$custom_ip" != "0.0.0.0" ] && ! host_can_bind_ipv4 "$custom_ip"; then
                        echo -e "${RED}本机无法监听 ${custom_ip}，请检查本机网卡地址${NC}"
                        continue
                    fi
                    HTTP_BIND="$custom_ip"
                    echo -e "${GREEN}✓ 将监听 ${HTTP_BIND}:${PORT}${NC}"
                    return 0
                done
                ;;
            *)
                echo -e "${RED}请输入 1、2 或 3${NC}"
                ;;
        esac
    done
}

verify_code() {
    local sender_desc="$1" code="$2" input
    echo -e "${BLUE}已发送测试消息到 ${sender_desc}${NC}"
    input=$(ask "请输入消息中的 6 位验证码" "")
    if [ "$input" != "$code" ]; then
        echo -e "${RED}验证码不匹配，通知渠道验证失败${NC}"
        return 1
    fi
    echo -e "${GREEN}✓ 通知渠道验证通过${NC}"
}

cap_login() {
    local base="$1" admin_key="$2"
    curl -fsS -X POST "${base%/}/auth/login" \
        -H 'Content-Type: application/json' \
        -d "{\"admin_key\":\"$(json_escape "$admin_key")\"}" 2>/dev/null
}

cap_create_key() {
    local base="$1" token="$2" hash="$3" name="$4" origin="$5" auth body
    auth=$(printf '{"token":"%s","hash":"%s"}' "$(json_escape "$token")" "$(json_escape "$hash")" | base64 | tr -d '\n')
    body="{\"name\":\"$(json_escape "$name")\",\"instrumentation\":true,\"blockAutomatedBrowsers\":false"
    if [ -n "$origin" ]; then
        body="${body},\"corsOrigins\":[\"$(json_escape "$origin")\"]"
    fi
    body="${body}}"
    curl -fsS -X POST "${base%/}/server/keys" \
        -H "Authorization: Bearer ${auth}" \
        -H 'Content-Type: application/json' \
        -d "$body" 2>/dev/null
}

extract_json_string() {
    python3 -c 'import json,sys; data=json.load(sys.stdin); print(data.get(sys.argv[1], ""))' "$1" 2>/dev/null
}

cap_key_ready() {
    local base="http://127.0.0.1:${CAP_HTTP_PORT}"
    [ -n "${CAP_SITE_KEY:-}" ] || return 1
    curl -fsS "${base}/${CAP_SITE_KEY}/challenge" >/dev/null 2>&1
}

get_current_admin_suffix() {
    local line
    line=$( (compose logs --no-color app 2>/dev/null || true) | grep '"msg":"Admin suffix"' | tail -n1 || true )
    [ -n "$line" ] || return 1
    printf '%s' "$line" | python3 -c 'import json,sys
line=sys.stdin.read().strip()
if not line:
    raise SystemExit(1)
try:
    print(json.loads(line).get("suffix",""))
except Exception:
    raise SystemExit(1)'
}

auto_configure_cap() {
    local base="http://127.0.0.1:${CAP_HTTP_PORT}" origin="$1" login token hash created site secret
    echo -e "${YELLOW}>>> 自动初始化 Cap Site Key...${NC}"
    for _ in 1 2 3 4 5 6 7 8 9 10; do
        if curl -fsS "${base}/" >/dev/null 2>&1; then break; fi
        sleep 2
    done
    login=$(cap_login "$base" "$CAP_ADMIN_KEY" || true)
    token=$(printf '%s' "$login" | extract_json_string session_token)
    hash=$(printf '%s' "$login" | extract_json_string hashed_token)
    if [ -z "$token" ] || [ -z "$hash" ]; then
        echo -e "${YELLOW}⚠ Cap 登录接口暂不可用，保留控制台手动入口${NC}"
        return 1
    fi
    created=$(cap_create_key "$base" "$token" "$hash" "Shortlink" "$origin" || true)
    site=$(printf '%s' "$created" | extract_json_string siteKey)
    secret=$(printf '%s' "$created" | extract_json_string secretKey)
    if [ -z "$site" ] || [ -z "$secret" ]; then
        echo -e "${YELLOW}⚠ Cap key 创建接口未返回密钥，保留控制台手动入口${NC}"
        return 1
    fi
    CAP_SITE_KEY="$site"
    CAP_SECRET_KEY="$secret"
    CAP_VERIFY_URL="http://cap:3000/${CAP_SITE_KEY}/siteverify"
    CAP_API_ENDPOINT="/cap/${CAP_SITE_KEY}/"
    echo -e "${GREEN}✓ Cap Site Key 已自动创建并写回配置${NC}"
    return 0
}

test_channel() {
    local channel="$1" code msg
    code=$(gencode)
    msg="【Shortlink】部署通知测试\n验证码：${code}\n收到并输入验证码后才会继续部署。"
    case "$channel" in
        feishu) send_feishu "$FEISHU_WEBHOOK" "$FEISHU_SECRET" "$msg" && verify_code "飞书" "$code" ;;
        telegram) send_telegram "$TELEGRAM_BOT_TOKEN" "$TELEGRAM_CHAT_ID" "$msg" && verify_code "Telegram" "$code" ;;
        dingtalk) send_dingtalk "$DINGTALK_WEBHOOK" "$DINGTALK_SECRET" "$msg" && verify_code "钉钉" "$code" ;;
        wecom) send_wecom "$WECOM_WEBHOOK" "$msg" && verify_code "企业微信" "$code" ;;
        bark) send_bark "$BARK_KEY" "$BARK_ENDPOINT" "$msg" && verify_code "Bark" "$code" ;;
        discord) send_discord "$DISCORD_WEBHOOK" "$msg" && verify_code "Discord" "$code" ;;
        email) send_email "$EMAIL_HOST" "$EMAIL_PORT" "$EMAIL_USER" "$EMAIL_PASS" "$EMAIL_FROM" "$EMAIL_TO" "$msg" && verify_code "Email" "$code" ;;
        webhook) send_webhook "$WEBHOOK_URL" "$WEBHOOK_SECRET" "$msg" && verify_code "Webhook" "$code" ;;
        *) return 1 ;;
    esac
}

configure_notifications() {
    FEISHU_ENABLED=false; TELEGRAM_ENABLED=false; DINGTALK_ENABLED=false; WECOM_ENABLED=false
    BARK_ENABLED=false; DISCORD_ENABLED=false; EMAIL_ENABLED=false; WEBHOOK_ENABLED=false

    echo ""
    echo -e "${YELLOW}>>> 通知渠道配置${NC}"
    echo "管理后缀轮换、登录告警等会发送到通知渠道。建议至少配置一个。"
    echo "可选渠道：1) 飞书  2) Telegram  3) 钉钉  4) 企业微信  5) Bark  6) Discord  7) Email  8) Webhook  0) 跳过"

    local choice ok=false
    while [ "$ok" = "false" ]; do
        choice=$(ask "请选择通知渠道编号" "1")
        case "$choice" in
            1|feishu|飞书)
                FEISHU_WEBHOOK=$(ask "飞书 Webhook URL" "${FEISHU_WEBHOOK:-}")
                FEISHU_SECRET=$(ask "飞书签名 Secret（可选）" "${FEISHU_SECRET:-}" "true")
                [ -n "$FEISHU_WEBHOOK" ] || { echo -e "${RED}Webhook 不能为空${NC}"; continue; }
                FEISHU_ENABLED=true; test_channel feishu && ok=true ;;
            2|telegram|Telegram)
                echo -e "${YELLOW}Telegram 安全提示：请使用私聊 Chat ID 或可信私有群，不要把 Bot 拉入公开群；本项目不会接收 Telegram 命令，陌生人无法通过 Bot 查询后缀。${NC}"
                TELEGRAM_BOT_TOKEN=$(ask "Telegram Bot Token" "${TELEGRAM_BOT_TOKEN:-}" "true")
                TELEGRAM_CHAT_ID=$(ask "Telegram Chat ID" "${TELEGRAM_CHAT_ID:-}")
                [ -n "$TELEGRAM_BOT_TOKEN" ] && [ -n "$TELEGRAM_CHAT_ID" ] || { echo -e "${RED}Bot Token 和 Chat ID 不能为空${NC}"; continue; }
                TELEGRAM_ENABLED=true; test_channel telegram && ok=true ;;
            3|dingtalk|钉钉)
                DINGTALK_WEBHOOK=$(ask "钉钉 Webhook URL" "${DINGTALK_WEBHOOK:-}")
                DINGTALK_SECRET=$(ask "钉钉签名 Secret（可选）" "${DINGTALK_SECRET:-}" "true")
                [ -n "$DINGTALK_WEBHOOK" ] || { echo -e "${RED}Webhook 不能为空${NC}"; continue; }
                DINGTALK_ENABLED=true; test_channel dingtalk && ok=true ;;
            4|wecom|企业微信)
                WECOM_WEBHOOK=$(ask "企业微信机器人 Webhook URL" "${WECOM_WEBHOOK:-}")
                [ -n "$WECOM_WEBHOOK" ] || { echo -e "${RED}Webhook 不能为空${NC}"; continue; }
                WECOM_ENABLED=true; test_channel wecom && ok=true ;;
            5|bark|Bark)
                BARK_KEY=$(ask "Bark Key" "${BARK_KEY:-}")
                BARK_ENDPOINT=$(ask "Bark Endpoint" "${BARK_ENDPOINT:-https://api.day.app}")
                [ -n "$BARK_KEY" ] || { echo -e "${RED}Bark Key 不能为空${NC}"; continue; }
                BARK_ENABLED=true; test_channel bark && ok=true ;;
            6|discord|Discord)
                DISCORD_WEBHOOK=$(ask "Discord Webhook URL" "${DISCORD_WEBHOOK:-}")
                [ -n "$DISCORD_WEBHOOK" ] || { echo -e "${RED}Webhook 不能为空${NC}"; continue; }
                DISCORD_ENABLED=true; test_channel discord && ok=true ;;
            7|email|Email)
                EMAIL_HOST=$(ask "SMTP Host" "${EMAIL_HOST:-}")
                EMAIL_PORT=$(ask "SMTP Port" "${EMAIL_PORT:-587}")
                EMAIL_USER=$(ask "SMTP Username" "${EMAIL_USER:-}")
                EMAIL_PASS=$(ask "SMTP Password" "${EMAIL_PASS:-}" "true")
                EMAIL_FROM=$(ask "发件人 From" "${EMAIL_FROM:-$EMAIL_USER}")
                EMAIL_TO=$(ask "收件人 To（多个用逗号分隔）" "${EMAIL_TO:-}")
                [ -n "$EMAIL_HOST" ] && [ -n "$EMAIL_TO" ] && [ -n "$EMAIL_FROM" ] || { echo -e "${RED}Host/From/To 不能为空${NC}"; continue; }
                EMAIL_ENABLED=true; test_channel email && ok=true ;;
            8|webhook|Webhook)
                WEBHOOK_URL=$(ask "通用 Webhook URL" "${WEBHOOK_URL:-}")
                WEBHOOK_SECRET=$(ask "X-Webhook-Secret（可选）" "${WEBHOOK_SECRET:-}" "true")
                [ -n "$WEBHOOK_URL" ] || { echo -e "${RED}Webhook URL 不能为空${NC}"; continue; }
                WEBHOOK_ENABLED=true; test_channel webhook && ok=true ;;
            0|skip|跳过)
                if ask_yes_no "跳过通知会导致后缀变更只能从日志/后台查看，确认跳过吗" "n"; then
                    ok=true
                fi ;;
            *) echo -e "${RED}无效选择${NC}" ;;
        esac
    done
}

main() {
    for cmd in python3 git curl openssl; do
        command -v "$cmd" >/dev/null 2>&1 || { echo "缺少依赖: $cmd" >&2; return 1; }
    done
    python3 -c 'import sys; sys.exit(0 if sys.version_info >= (3, 9) else 1)' || { echo "需要 Python 3.9+" >&2; return 1; }
    echo "Shortlink $(cat "$SCRIPT_DIR/VERSION") 安装向导"
    ensure_docker
    ensure_buildx
    echo -e "${GREEN}Docker: $(docker --version)${NC}"
    echo ""

    if [ "$SKIP_DOCKER_MIRROR" = "true" ]; then
        echo -e "${YELLOW}>>> 已跳过 Docker 镜像加速配置${NC}"
    else
        configure_mirror
    fi
    if [ "$SKIP_IMAGE_PULLS" = "true" ]; then
        echo -e "${YELLOW}>>> 已跳过预拉取镜像${NC}"
    else
        pull_images
        for img in "tiago2/cap:latest" "valkey/valkey:9-alpine"; do
            pull_retry "$img" || echo -e "${YELLOW}${img} 拉取失败，启动时会自动重试${NC}"
        done
    fi
    echo ""

    echo -e "${YELLOW}>>> 生成安全密钥...${NC}"
    if [ -f "$ENV_FILE" ]; then
        echo -e "${BLUE}   检测到既有 ${ENV_FILE} — 安全解析并复用其中的密钥/密码（如需重置请先 ${COMPOSE_CMD} down -v）${NC}"
        load_existing_env "$ENV_FILE"
    fi
    require_db_passwords_for_existing_volume
    ENCRYPTION_KEY="${ENCRYPTION_KEY:-$(genkey)}"
    SESSION_SECRET="${ADMIN_SESSION_SECRET:-$(genkey)}"
    HASHIDS_SALT="${HASHIDS_SALT:-$(genkey)}"
    DB_PASSWORD="${DB_PASSWORD:-$(genkey)}"
    DB_ROOT_PASSWORD="${DB_ROOT_PASSWORD:-$(genkey)}"
    REDIS_PASSWORD="${REDIS_PASSWORD:-$(genkey)}"
    CAP_ADMIN_KEY="${CAP_ADMIN_KEY:-$(genkey)}"
    require_db_passwords_for_existing_volume
    echo -e "${GREEN}✓ 密钥已就绪${NC}"
    echo ""

    echo -e "${YELLOW}>>> 必要配置${NC}"
    while true; do
        ADMIN_PASSWORD=$(ask "管理员密码 (用户名admin)" "" "true")
        [ -n "$ADMIN_PASSWORD" ] && break
        echo -e "${RED}密码不能为空${NC}"
    done

    while true; do
        PORT=$(ask "对外访问端口" "${HTTP_PORT:-8080}")
        PORT=$(sanitize "$PORT")
        validate_port "$PORT" && break
        echo -e "${RED}无效端口，请输入 1-65535${NC}"
    done

    configure_http_bind

    DB_USER=$(ask "数据库用户名" "${DB_USER:-shortlink}")
    DB_NAME=$(ask "数据库名称" "${DB_NAME:-shortlink}")
    if [ -z "${CAP_HTTP_PORT:-}" ] || [ "${CAP_HTTP_PORT:-}" = "3000" ]; then
        CAP_HTTP_PORT="$(random_port)"
    fi
    CAP_HTTP_PORT=$(ask "Cap 本地管理端口（仅绑定 127.0.0.1，回车使用随机安全端口）" "$CAP_HTTP_PORT")
    CAP_HTTP_PORT=$(sanitize "$CAP_HTTP_PORT")
    validate_port "$CAP_HTTP_PORT" || CAP_HTTP_PORT="$(random_port)"
    CAP_HTTP_BIND="${CAP_HTTP_BIND:-127.0.0.1}"
    CAP_INTERNAL_URL="${CAP_INTERNAL_URL:-http://cap:3000}"
    CAP_API_ENDPOINT="${CAP_API_ENDPOINT:-/cap/${CAP_SITE_KEY:-}/}"
    CAP_VERIFY_URL="${CAP_VERIFY_URL:-http://cap:3000/${CAP_SITE_KEY:-}/siteverify}"
    configure_notifications

    echo -e "${YELLOW}>>> 写入 ${ENV_FILE} ...${NC}"
    {
        echo "# Shortlink — $(date '+%Y-%m-%d %H:%M:%S')"
        write_env_var COMPOSE_PROJECT_NAME "$(compose_project_name)"
        write_env_var CONTAINER_PREFIX "${CONTAINER_PREFIX:-shortlink}"
        write_env_var ADMIN_USERNAME admin
        write_env_var ADMIN_PASSWORD "$ADMIN_PASSWORD"
        write_env_var ENCRYPTION_KEY "$ENCRYPTION_KEY"
        write_env_var ADMIN_SESSION_SECRET "$SESSION_SECRET"
        write_env_raw SERVER_PORT "$PORT"
        write_env_var SERVER_MODE release
        echo "# Host bind address. Defaults to 127.0.0.1; set to a SafeLine/Docker bridge"
        echo "# IP (e.g. 172.30.0.1 / 172.22.222.1) when proxied by SafeLine WAF."
        write_env_var HTTP_BIND "${HTTP_BIND:-127.0.0.1}"
        write_env_raw HTTP_PORT "$PORT"
        write_env_var DB_USER "$DB_USER"
        write_env_var DB_PASSWORD "$DB_PASSWORD"
        write_env_var DB_NAME "$DB_NAME"
        write_env_var DB_ROOT_PASSWORD "$DB_ROOT_PASSWORD"
        write_env_var REDIS_PASSWORD "$REDIS_PASSWORD"
        write_env_var HASHIDS_SALT "$HASHIDS_SALT"
        write_env_raw SNOWFLAKE_WORKER_ID 1
        write_env_raw SNOWFLAKE_DATACENTER_ID 1
        write_env_raw CAPTCHA_ENABLED "${CAPTCHA_ENABLED:-true}"
        write_env_var CAPTCHA_PROVIDER "${CAPTCHA_PROVIDER:-cap}"
        write_env_var CAPTCHA_MODE "${CAPTCHA_MODE:-adaptive}"
        write_env_var CAPTCHA_NORMAL_PROVIDER "${CAPTCHA_NORMAL_PROVIDER:-cap}"
        write_env_var CAPTCHA_ESCALATION_PROVIDER "${CAPTCHA_ESCALATION_PROVIDER:-turnstile}"
        write_env_raw CAPTCHA_FAILURE_THRESHOLD "${CAPTCHA_FAILURE_THRESHOLD:-3}"
        write_env_raw CAPTCHA_RISK_WINDOW_SECONDS "${CAPTCHA_RISK_WINDOW_SECONDS:-600}"
        write_env_var CAP_SITE_KEY "${CAP_SITE_KEY:-}"
        write_env_var CAP_SECRET_KEY "${CAP_SECRET_KEY:-}"
        write_env_var CAP_VERIFY_URL "${CAP_VERIFY_URL:-}"
        write_env_var CAP_API_ENDPOINT "${CAP_API_ENDPOINT:-}"
        write_env_var CAP_ADMIN_KEY "$CAP_ADMIN_KEY"
        write_env_var CAP_HTTP_BIND "$CAP_HTTP_BIND"
        write_env_raw CAP_HTTP_PORT "$CAP_HTTP_PORT"
        write_env_var CAP_INTERNAL_URL "$CAP_INTERNAL_URL"
        write_env_raw FEISHU_ENABLED "$FEISHU_ENABLED"
        write_env_var FEISHU_WEBHOOK "${FEISHU_WEBHOOK:-}"
        write_env_var FEISHU_SECRET "${FEISHU_SECRET:-}"
        write_env_raw TELEGRAM_ENABLED "$TELEGRAM_ENABLED"
        write_env_var TELEGRAM_BOT_TOKEN "${TELEGRAM_BOT_TOKEN:-}"
        write_env_var TELEGRAM_CHAT_ID "${TELEGRAM_CHAT_ID:-}"
        write_env_raw DINGTALK_ENABLED "$DINGTALK_ENABLED"
        write_env_var DINGTALK_WEBHOOK "${DINGTALK_WEBHOOK:-}"
        write_env_var DINGTALK_SECRET "${DINGTALK_SECRET:-}"
        write_env_raw WECOM_ENABLED "$WECOM_ENABLED"
        write_env_var WECOM_WEBHOOK "${WECOM_WEBHOOK:-}"
        write_env_raw BARK_ENABLED "$BARK_ENABLED"
        write_env_var BARK_KEY "${BARK_KEY:-}"
        write_env_var BARK_ENDPOINT "${BARK_ENDPOINT:-}"
        write_env_raw DISCORD_ENABLED "$DISCORD_ENABLED"
        write_env_var DISCORD_WEBHOOK "${DISCORD_WEBHOOK:-}"
        write_env_raw EMAIL_ENABLED "$EMAIL_ENABLED"
        write_env_var EMAIL_HOST "${EMAIL_HOST:-}"
        write_env_var EMAIL_PORT "${EMAIL_PORT:-587}"
        write_env_var EMAIL_USER "${EMAIL_USER:-}"
        write_env_var EMAIL_PASS "${EMAIL_PASS:-}"
        write_env_var EMAIL_FROM "${EMAIL_FROM:-}"
        write_env_var EMAIL_TO "${EMAIL_TO:-}"
        write_env_raw WEBHOOK_ENABLED "$WEBHOOK_ENABLED"
        write_env_var WEBHOOK_URL "${WEBHOOK_URL:-}"
        write_env_var WEBHOOK_SECRET "${WEBHOOK_SECRET:-}"
    } > "$ENV_FILE"
    echo -e "${GREEN}✓ ${ENV_FILE} 已生成 (绑定 ${HTTP_BIND}:${PORT})${NC}"

    mkdir -p "$(dirname "$CONFIG_FILE")"
    cat > "$CONFIG_FILE" << ENDCFG
server: {port: ${PORT}, mode: release, trusted_proxy: true}
database: {driver: mysql, host: mysql, port: 3306, user: $(yaml_quote "$DB_USER"), password: $(yaml_quote "$DB_PASSWORD"), dbname: $(yaml_quote "$DB_NAME"), charset: utf8mb4, max_open: 50, max_idle: 10}
redis: {addr: redis:6379, password: $(yaml_quote "$REDIS_PASSWORD"), db: 0}
admin: {username: admin, password: $(yaml_quote "$ADMIN_PASSWORD"), session_secret: $(yaml_quote "$SESSION_SECRET")}
encryption: {key: $(yaml_quote "$ENCRYPTION_KEY")}
shortlink: {default_length: 6, max_custom_length: 32, min_custom_length: 4, hashids_salt: $(yaml_quote "$HASHIDS_SALT"), snowflake_worker: 1, snowflake_datacenter: 1}
rate_limit: {create_per_minute: 10, redirect_per_minute: 60}
cloudflare: {enabled: false, site_key: "", secret_key: ""}
captcha:
  enabled: ${CAPTCHA_ENABLED:-true}
  provider: cap
  mode: adaptive
  normal_provider: cap
  escalation_provider: turnstile
  failure_threshold: 3
  risk_window_seconds: 600
  cap: {site_key: $(yaml_quote "${CAP_SITE_KEY:-}"), secret_key: $(yaml_quote "${CAP_SECRET_KEY:-}"), verify_url: $(yaml_quote "${CAP_VERIFY_URL:-}"), api_endpoint: $(yaml_quote "${CAP_API_ENDPOINT:-}")}
  playcaptcha: {enabled: false, site_key: "", secret_key: "", endpoint: ""}
notification:
  feishu: {enabled: ${FEISHU_ENABLED}, webhook: $(yaml_quote "${FEISHU_WEBHOOK:-}"), secret: $(yaml_quote "${FEISHU_SECRET:-}")}
  telegram: {enabled: ${TELEGRAM_ENABLED}, bot_token: $(yaml_quote "${TELEGRAM_BOT_TOKEN:-}"), chat_id: $(yaml_quote "${TELEGRAM_CHAT_ID:-}")}
  dingtalk: {enabled: ${DINGTALK_ENABLED}, webhook: $(yaml_quote "${DINGTALK_WEBHOOK:-}"), secret: $(yaml_quote "${DINGTALK_SECRET:-}")}
  wecom: {enabled: ${WECOM_ENABLED}, webhook: $(yaml_quote "${WECOM_WEBHOOK:-}")}
  bark: {enabled: ${BARK_ENABLED}, key: $(yaml_quote "${BARK_KEY:-}"), endpoint: $(yaml_quote "${BARK_ENDPOINT:-}")}
  discord: {enabled: ${DISCORD_ENABLED}, webhook: $(yaml_quote "${DISCORD_WEBHOOK:-}")}
  email: {enabled: ${EMAIL_ENABLED}, host: $(yaml_quote "${EMAIL_HOST:-}"), port: $(yaml_quote "${EMAIL_PORT:-587}"), user: $(yaml_quote "${EMAIL_USER:-}"), pass: $(yaml_quote "${EMAIL_PASS:-}"), from: $(yaml_quote "${EMAIL_FROM:-}"), to: $(yaml_quote "${EMAIL_TO:-}")}
  webhook: {enabled: ${WEBHOOK_ENABLED}, url: $(yaml_quote "${WEBHOOK_URL:-}"), secret: $(yaml_quote "${WEBHOOK_SECRET:-}")}
features: {allow_custom_code: true, require_privacy_agree: true}
background: {enabled: false, url: "", type: image}
ENDCFG
    chmod 600 "$ENV_FILE" "$CONFIG_FILE" 2>/dev/null || true
    echo -e "${GREEN}✓ ${CONFIG_FILE} 已生成${NC}"

    echo ""
    echo -e "${YELLOW}>>> 构建并启动...${NC}"
    compose build --pull \
        --build-arg "APP_VERSION=$(cat "$SCRIPT_DIR/VERSION")" \
        --build-arg "VCS_REF=$(git rev-parse HEAD 2>/dev/null || echo unknown)" \
        --build-arg "SHORTLINK_PROJECT=$(compose_project_name)"
    compose up -d --no-build --remove-orphans
    wait_for_app_ready

    if ! cap_key_ready; then
        [ -n "${CAP_SITE_KEY:-}" ] && echo -e "${YELLOW}⚠ 既有 Cap Site Key 不可用，正在重新创建...${NC}"
        CAP_SITE_KEY=""
        CAP_SECRET_KEY=""
        auto_configure_cap "" || true
    fi
    if [ -n "${CAP_SITE_KEY:-}" ] && [ -n "${CAP_SECRET_KEY:-}" ]; then
        CAP_VERIFY_URL="http://cap:3000/${CAP_SITE_KEY}/siteverify"
        CAP_API_ENDPOINT="/cap/${CAP_SITE_KEY}/"
        CAP_SITE_KEY="$CAP_SITE_KEY" CAP_SECRET_KEY="$CAP_SECRET_KEY" CAP_VERIFY_URL="$CAP_VERIFY_URL" CAP_API_ENDPOINT="$CAP_API_ENDPOINT" python3 - <<'PY'
import os
from pathlib import Path

def dotenv_quote(v):
    return '"' + v.replace('\\', '\\\\').replace('"', '\\"').replace('$', '\\$').replace('`', '\\`').replace('\n', '\\n') + '"'

p = Path(os.environ.get('SHORTLINK_ENV_FILE') or '.env')
s = p.read_text()
repls = {
    'CAP_SITE_KEY': os.environ['CAP_SITE_KEY'],
    'CAP_SECRET_KEY': os.environ['CAP_SECRET_KEY'],
    'CAP_VERIFY_URL': os.environ['CAP_VERIFY_URL'],
    'CAP_API_ENDPOINT': os.environ['CAP_API_ENDPOINT'],
}
for k, v in repls.items():
    lines = s.splitlines()
    found = False
    out = []
    q = dotenv_quote(v)
    for line in lines:
        if line.startswith(k + '='):
            out.append(k + '=' + q)
            found = True
        else:
            out.append(line)
    if not found:
        out.append(k + '=' + q)
    s = '\n'.join(out) + '\n'
p.write_text(s)

c = Path(os.environ.get('SHORTLINK_CONFIG_FILE') or 'configs/config.yaml')
y = c.read_text()
lines = []
for line in y.splitlines():
    if line.lstrip().startswith('cap: {'):
        indent = line[:len(line) - len(line.lstrip())]
        line = (indent + 'cap: {site_key: "' + repls['CAP_SITE_KEY'] + '", secret_key: "' + repls['CAP_SECRET_KEY'] +
                '", verify_url: "' + repls['CAP_VERIFY_URL'] + '", api_endpoint: "' + repls['CAP_API_ENDPOINT'] + '"}')
    lines.append(line)
c.write_text('\n'.join(lines) + '\n')
PY
        SHORTLINK_ENV_FILE="$ENV_FILE" SHORTLINK_CONFIG_FILE="$CONFIG_FILE" compose up -d app
    fi

    python3 "$SCRIPT_DIR/scripts/lifecycle.py" record
    ADMIN_SUFFIX="$(get_current_admin_suffix || true)"
    local display_host="${HTTP_BIND:-127.0.0.1}"
    echo ""
    echo -e "${GREEN}========================================${NC}"
    echo -e "${GREEN}   部署成功！${NC}"
    echo -e "${GREEN}========================================${NC}"
    echo ""
    echo -e "📌 访问地址: ${BLUE}http://${display_host}:${PORT}${NC}"
    echo -e "📌 管理员账号: ${BLUE}admin${NC}"
    echo -e "📌 管理员密码: ${BLUE}${ADMIN_PASSWORD}${NC}"
    if [ -n "${ADMIN_SUFFIX:-}" ]; then
        echo -e "📌 当前后缀: ${BLUE}${ADMIN_SUFFIX}${NC}"
        echo -e "📌 管理后台: ${BLUE}http://${display_host}:${PORT}/${ADMIN_SUFFIX}/${NC}"
    else
        echo -e "📌 管理后台: ${BLUE}请查看应用日志中的 Admin suffix${NC}"
    fi
    if [ "${SAFELINE_MODE:-false}" = "true" ] || [ "$display_host" != "127.0.0.1" ]; then
        echo -e "📌 雷池 (SafeLine) 上游服务器请填写: ${BLUE}http://${display_host}:${PORT}${NC}"
        echo -e "📌 提示: 雷池控制台开启反向代理后，建议确保防火墙仅放行雷池网桥访问 ${display_host}:${PORT}。"
    else
        echo -e "📌 已绑定回环 (127.0.0.1) — 外网访问请自行配置 Nginx 反代到 ${BLUE}127.0.0.1:${PORT}${NC}"
    fi
    echo -e "📌 Cap 控制台: ${BLUE}http://127.0.0.1:${CAP_HTTP_PORT}${NC}（本机随机端口，不暴露公网）"
    echo -e "📌 Cap 公网页面/组件统一走 Shortlink 同域反代: ${BLUE}/cap/${NC}；反代公网时只需要把域名指向 Shortlink 主服务。"
    echo -e "📌 Cap 管理密钥已写入 .env 的 CAP_ADMIN_KEY；脚本会尽量自动创建 Site Key/Secret。"
    echo ""
    echo -e "${YELLOW}TOTP 绑定:${NC}"
    echo -e "  ${BLUE}登录后台后，在设置/TOTP 页面查看并绑定验证器${NC}"
    echo ""
    echo -e "  管理: bash manage.sh"
    echo -e "  升级: bash update.sh"
    echo -e "  卸载: bash uninstall.sh"
    echo -e "  停止: docker compose down"
    echo -e "  日志: docker compose logs -f app"
}
case "${1:-}" in
    upgrade|--upgrade|update)
        shift
        exec bash "$SCRIPT_DIR/update.sh" "$@"
        ;;
    uninstall)
        shift
        exec bash "$SCRIPT_DIR/uninstall.sh" "$@"
        ;;
    ""|install)
        if [ "$#" -gt 0 ]; then shift; fi
        if [ "$#" -ne 0 ]; then echo "安装模式不接受额外参数" >&2; exit 2; fi
        export PYTHONDONTWRITEBYTECODE=1
        exec python3 "$SCRIPT_DIR/scripts/lifecycle.py" install
        ;;
    --install-internal)
        main
        ;;
    check-safeline)
        sl_container="$(detect_safeline_container || true)"
        if [ -n "$sl_container" ]; then
            echo -e "${BLUE}检测到雷池容器: ${sl_container}${NC}"
        else
            echo -e "${YELLOW}未检测到运行中的雷池容器，将仅检测宿主机可监听的网桥/内网 IP${NC}"
        fi
        set +e
        sl_ip="$(find_safeline_listen_ip "$sl_container")"
        sl_rc=$?
        set -e
        if [ "$sl_rc" -eq 0 ] && [ -n "$sl_ip" ]; then
            echo -e "${GREEN}✓ 推荐监听 IP（雷池容器实测可连通 + 本机可监听）: ${sl_ip}${NC}"
            exit 0
        elif [ "$sl_rc" -eq 2 ] && [ -n "$sl_ip" ]; then
            echo -e "${YELLOW}⚠ 候选监听 IP（本机可监听，未完成容器实测）: ${sl_ip}${NC}"
            exit 0
        else
            echo -e "${RED}✗ 未找到可用的监听 IP${NC}" >&2
            exit 1
        fi
        ;;
    --help|-h)
        echo "Shortlink $(cat "$SCRIPT_DIR/VERSION")"
        echo "用法: bash deploy.sh [install|upgrade|uninstall|check-safeline]"
        echo "统一管理入口: bash manage.sh"
        ;;
    *)
        echo "用法: bash deploy.sh [install|upgrade|uninstall]" >&2
        exit 2
        ;;
esac
