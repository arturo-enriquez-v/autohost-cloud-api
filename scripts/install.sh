#!/usr/bin/env bash
# ==============================================================================
# AutoHost Self-Hosted 1-Click Installer
# Installs Docker Compose stack (Postgres + API + Web) and the host Agent
#
#   curl -fsSL https://github.com/arturo-enriquez-v/autohost-cloud-api/releases/latest/download/install.sh | sudo bash
#
# Running it again upgrades to the latest release and keeps the existing .env.
#   AUTOHOST_VERSION   Release of the panel (API + web) to install, e.g. v1.0.0; default: the latest
#   AGENT_VERSION      Release of the agent, e.g. v1.18.0; default: the latest
#   CLOUDFLARE_SERVER_TUNNEL_ENABLED=true
#                      Run one Cloudflare Tunnel on this server with the admin's Cloudflare account, for the
#                      containers of every node. Off by default: each node can run its own tunnel from its
#                      Proxy page. Given on a re-run, it changes the existing .env.
# ==============================================================================

set -euo pipefail

REPO_API="arturo-enriquez-v/autohost-cloud-api"
REPO_AGENT="arturo-enriquez-v/autohost-agent"
AUTOHOST_VERSION="${AUTOHOST_VERSION:-}"
AGENT_VERSION="${AGENT_VERSION:-}"
# Empty = keep what the .env says (off on a new install).
CLOUDFLARE_SERVER_TUNNEL_ENABLED="${CLOUDFLARE_SERVER_TUNNEL_ENABLED:-}"
case "$CLOUDFLARE_SERVER_TUNNEL_ENABLED" in
    ""|true|false) ;;
    *) echo "CLOUDFLARE_SERVER_TUNNEL_ENABLED must be true or false" >&2; exit 1 ;;
esac

BOLD='\033[1m'
GREEN='\033[0;32m'
BLUE='\033[0;34m'
YELLOW='\033[1;33m'
RED='\033[0;31m'
NC='\033[0m' # No Color

info() {
    echo -e "${BLUE}[INFO]${NC} $*"
}

success() {
    echo -e "${GREEN}[SUCCESS]${NC} $*"
}

warn() {
    echo -e "${YELLOW}[WARN]${NC} $*"
}

error() {
    echo -e "${RED}[ERROR]${NC} $*" >&2
}

banner() {
    echo -e "${BLUE}${BOLD}"
    cat << "EOF"
    _         _        _   _           _   
   / \  _   _| |_ ___ | | | | ___  ___| |_ 
  / _ \| | | | __/ _ \| |_| |/ _ \/ __| __|
 / ___ \ |_| | || (_) |  _  | (_) \__ \ |_ 
/_/   \_\__,_|\__\___/|_| |_|\___/|___/\__|

      Self-Hosted Unified Installer
EOF
    echo -e "${NC}"
}

# 1. Root verification
check_root() {
    if [[ $EUID -ne 0 ]]; then
        error "This script must be run as root or with sudo:"
        echo "  curl -fsSL https://github.com/${REPO_API}/releases/latest/download/install.sh | sudo bash"
        exit 1
    fi
}

# 2. OS & Architecture Detection
detect_arch() {
    local os
    os="$(uname -s | tr '[:upper:]' '[:lower:]')"
    if [[ "$os" != "linux" ]]; then
        error "AutoHost currently supports Linux only."
        exit 1
    fi

    local machine
    machine="$(uname -m)"
    case "$machine" in
        x86_64|amd64)
            ARCH="amd64"
            ;;
        aarch64|arm64)
            ARCH="arm64"
            ;;
        *)
            error "Unsupported architecture: $machine (only amd64 and arm64 are supported)"
            exit 1
            ;;
    esac
    info "Detected system: Linux ($ARCH)"
}

# 2b. Release resolution
# The latest tag comes from the github.com redirect (/releases/latest -> /releases/tag/<tag>) rather than
# api.github.com, which allows only 60 anonymous requests an hour.
latest_tag() {
    local url
    url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$1/releases/latest" 2>/dev/null) || return 1
    case "$url" in
        */releases/tag/*) echo "${url##*/}" ;;
        *) return 1 ;;
    esac
}

resolve_versions() {
    if [[ -z "$AUTOHOST_VERSION" ]]; then
        AUTOHOST_VERSION=$(latest_tag "$REPO_API") || {
            error "Could not find the latest AutoHost release. Set AUTOHOST_VERSION (e.g. v1.0.0) and retry."
            exit 1
        }
    fi
    if [[ -z "$AGENT_VERSION" ]]; then
        AGENT_VERSION=$(latest_tag "$REPO_AGENT") || {
            error "Could not find the latest agent release. Set AGENT_VERSION (e.g. v1.18.0) and retry."
            exit 1
        }
    fi
    info "Installing AutoHost ${AUTOHOST_VERSION} with agent ${AGENT_VERSION}"
}

# set_env KEY VALUE FILE: replaces KEY's line, or appends it.
set_env() {
    if grep -q "^$1=" "$3"; then
        sed -i "s|^$1=.*|$1=$2|" "$3"
    else
        echo "$1=$2" >> "$3"
    fi
}

# 3. Detect primary host IP address, hostname, and Tailscale VPN
detect_ip() {
    # Detect Node Hostname
    if [[ -n "${AUTOHOST_NODE_NAME:-}" ]]; then
        NODE_HOSTNAME="$AUTOHOST_NODE_NAME"
    else
        NODE_HOSTNAME=$(hostname 2>/dev/null || cat /etc/hostname 2>/dev/null || uname -n || echo "autohost-master")
    fi
    info "Detected server hostname: $NODE_HOSTNAME"

    # Detect primary host LAN IP
    if [[ -n "${AUTOHOST_HOST_IP:-}" ]]; then
        HOST_IP="$AUTOHOST_HOST_IP"
    else
        HOST_IP=$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{print $7}' | head -n1 || true)
        if [[ -z "$HOST_IP" ]]; then
            HOST_IP=$(hostname -I 2>/dev/null | awk '{print $1}' || true)
        fi
        if [[ -z "$HOST_IP" ]]; then
            HOST_IP="127.0.0.1"
        fi
    fi
    info "Detected host LAN IP: $HOST_IP"

    # Detect Tailscale VPN IP if active
    TAILSCALE_IP=""
    if [[ -n "${AUTOHOST_TAILSCALE_IP:-}" ]]; then
        TAILSCALE_IP="$AUTOHOST_TAILSCALE_IP"
    elif command -v tailscale &>/dev/null; then
        TAILSCALE_IP=$(tailscale ip -4 2>/dev/null || true)
    fi
    if [[ -z "$TAILSCALE_IP" ]]; then
        TAILSCALE_IP=$(ip -4 addr show dev tailscale0 2>/dev/null | awk '/inet / {print $2}' | cut -d/ -f1 || true)
    fi

    if [[ -n "$TAILSCALE_IP" ]]; then
        success "Detected Tailscale VPN IP: $TAILSCALE_IP"
        API_ADVERTISED_IP="${AUTOHOST_API_ADVERTISED_IP:-$TAILSCALE_IP}"
    else
        API_ADVERTISED_IP="${AUTOHOST_API_ADVERTISED_IP:-$HOST_IP}"
    fi
}

# 4. Check & Install Dependencies (Docker, Compose, Curl)
check_dependencies() {
    info "Checking required dependencies..."

    if ! command -v curl &>/dev/null; then
        info "Installing curl..."
        apt-get update -y && apt-get install -y curl || yum install -y curl || true
    fi

    if ! command -v docker &>/dev/null; then
        info "Docker not found. Installing Docker engine via official get.docker.com script..."
        curl -fsSL https://get.docker.com | sh
        systemctl enable --now docker
    fi

    # Check for docker compose plugin
    if ! docker compose version &>/dev/null; then
        if command -v docker-compose &>/dev/null; then
            DOCKER_COMPOSE_CMD="docker-compose"
        else
            info "Installing Docker Compose plugin..."
            apt-get update -y && apt-get install -y docker-compose-plugin || true
            DOCKER_COMPOSE_CMD="docker compose"
        fi
    else
        DOCKER_COMPOSE_CMD="docker compose"
    fi

    success "Docker is installed and running ($($DOCKER_COMPOSE_CMD version 2>/dev/null | head -n1))."
}

# 5. Detect high-capacity disk mounts
detect_storage() {
    # If the user explicitly provided AUTOHOST_STORAGE_DIR, honor it immediately
    if [[ -n "${AUTOHOST_STORAGE_DIR:-}" ]]; then
        STORAGE_DIR="$AUTOHOST_STORAGE_DIR"
        info "Using specified storage directory: $STORAGE_DIR"
        return 0
    fi

    # Read existing STORAGE_DIR from .env if present
    local env_file="${AUTOHOST_INSTALL_DIR:-/opt/autohost}/.env"
    if [[ -f "$env_file" ]]; then
        local existing_storage
        existing_storage=$(grep "^AUTOHOST_STORAGE_DIR=" "$env_file" 2>/dev/null | cut -d= -f2- | tr -d '"' | tr -d "'" || true)
        if [[ -n "$existing_storage" ]]; then
            STORAGE_DIR="$existing_storage"
        fi
    fi

    # Detect mounted physical disks (starting with /dev/, excluding /boot, EFI, firmware)
    local mount_points=()
    local total_sizes=()
    local avail_sizes=()

    while read -r mount total avail dev; do
        [[ -z "$mount" ]] && continue
        if [[ "$mount" =~ ^/boot || "$mount" =~ firmware || "$mount" =~ /efi ]]; then
            continue
        fi
        local total_gb=$(( total / 1048576 ))
        local avail_gb=$(( avail / 1048576 ))
        mount_points+=("$mount")
        total_sizes+=("$total_gb")
        avail_sizes+=("$avail_gb")
    done < <(df -Pk 2>/dev/null | awk '$1 ~ /^\/dev/ {print $6, $2, $4, $1}' | sort -u -k1,1)

    local count=${#mount_points[@]}
    local root_avail=0
    local root_total=0
    local largest_non_root_mount=""
    local largest_non_root_avail=0
    local largest_non_root_total=0

    for ((i=0; i<count; i++)); do
        local m="${mount_points[i]}"
        local t="${total_sizes[i]}"
        local a="${avail_sizes[i]}"
        if [[ "$m" == "/" ]]; then
            root_avail="$a"
            root_total="$t"
        else
            if (( a > largest_non_root_avail )); then
                largest_non_root_mount="$m"
                largest_non_root_avail="$a"
                largest_non_root_total="$t"
            fi
        fi
    done

    local selected_mount="/"

    # If there is a non-root mount with more capacity (e.g., /media/disco with 200GB vs / with 20GB)
    if [[ -n "$largest_non_root_mount" ]] && (( largest_non_root_avail > root_avail )); then
        info "Detected secondary storage drive at $largest_non_root_mount (${largest_non_root_total} GB total, ${largest_non_root_avail} GB free)."

        # Interactive selection if stdin is a terminal
        if [[ -t 0 ]] && [[ "${DEBIAN_FRONTEND:-}" != "noninteractive" ]]; then
            echo ""
            echo -e "${YELLOW}${BOLD}Multiple storage disks detected:${NC}"
            echo -e "  [1] / (Root system disk)           - ${root_avail} GB free (${root_total} GB total)"
            echo -e "  [2] ${largest_non_root_mount} (Secondary disk) - ${largest_non_root_avail} GB free (${largest_non_root_total} GB total) ${GREEN}${BOLD}[Recommended]${NC}"
            echo ""
            read -r -p "Where should AutoHost store databases, backups & containers? [1/2, default: 2]: " choice
            if [[ "$choice" == "1" ]]; then
                selected_mount="/"
            else
                selected_mount="$largest_non_root_mount"
            fi
        else
            # Non-interactive: auto-select larger drive if root has < 50GB or secondary is at least 2x larger
            if (( root_avail < 50 )) || (( largest_non_root_avail > (root_avail * 2) )); then
                info "Auto-selecting high-capacity storage drive: $largest_non_root_mount"
                selected_mount="$largest_non_root_mount"
            else
                selected_mount="/"
            fi
        fi
    fi

    if [[ "$selected_mount" == "/" ]]; then
        STORAGE_DIR="${STORAGE_DIR:-/var/lib/autohost}"
    else
        STORAGE_DIR="${selected_mount%/}/autohost"
    fi

    info "AutoHost primary storage directory set to: $STORAGE_DIR"
}

# 6. Directory Setup & Seamless Migration
setup_directories() {
    INSTALL_DIR="${AUTOHOST_INSTALL_DIR:-/opt/autohost}"
    AGENT_DIR="${AUTOHOST_LOCAL_AGENT_DIR:-/etc/autohost}"

    info "Setting up directories in $INSTALL_DIR and $STORAGE_DIR..."
    mkdir -p "$INSTALL_DIR" "$STORAGE_DIR" "$STORAGE_DIR/shared" "$AGENT_DIR"
    chmod 755 "$INSTALL_DIR" "$STORAGE_DIR/shared"
    chmod 750 "$STORAGE_DIR" "$AGENT_DIR"

    # If STORAGE_DIR is on an external disk (not /var/lib/autohost)
    if [[ "$STORAGE_DIR" != "/var/lib/autohost" ]]; then
        # If /var/lib/autohost exists and has data (e.g. user mounted disk AFTER initial install)
        if [[ -d "/var/lib/autohost" && ! -L "/var/lib/autohost" ]]; then
            if [[ -n "$(ls -A /var/lib/autohost 2>/dev/null)" ]]; then
                info "Migrating existing data from /var/lib/autohost to $STORAGE_DIR..."
                rsync -a /var/lib/autohost/ "$STORAGE_DIR/" 2>/dev/null || cp -a /var/lib/autohost/* "$STORAGE_DIR/" 2>/dev/null || true
                mv /var/lib/autohost "/var/lib/autohost.bak.$(date +%s)"
                ln -s "$STORAGE_DIR" /var/lib/autohost
                success "Existing data migrated and symlinked /var/lib/autohost -> $STORAGE_DIR"
            else
                rmdir /var/lib/autohost 2>/dev/null || true
                ln -s "$STORAGE_DIR" /var/lib/autohost
            fi
        elif [[ ! -e "/var/lib/autohost" ]]; then
            ln -s "$STORAGE_DIR" /var/lib/autohost
            info "Created system symlink /var/lib/autohost -> $STORAGE_DIR"
        fi
    fi
}

# 7. Configure Docker data-root on secondary disk if applicable
configure_docker_storage() {
    if [[ "$STORAGE_DIR" == "/var/lib/autohost" ]]; then
        return 0
    fi

    local docker_target_dir="${STORAGE_DIR}/docker"
    local daemon_json="/etc/docker/daemon.json"

    # If daemon.json already has data-root configured, preserve it
    if [[ -f "$daemon_json" ]] && grep -q '"data-root"' "$daemon_json"; then
        return 0
    fi

    mkdir -p "$docker_target_dir"
    info "Configuring Docker data-root on secondary disk ($docker_target_dir)..."

    # If existing Docker root has data, sync it before switching
    if [[ -d "/var/lib/docker" ]] && [[ -n "$(ls -A /var/lib/docker 2>/dev/null)" ]]; then
        info "Syncing existing Docker data to $docker_target_dir..."
        systemctl stop docker 2>/dev/null || true
        rsync -a /var/lib/docker/ "$docker_target_dir/" 2>/dev/null || cp -a /var/lib/docker/* "$docker_target_dir/" 2>/dev/null || true
    fi

    mkdir -p /etc/docker
    if [[ ! -f "$daemon_json" ]]; then
        cat << EOF > "$daemon_json"
{
  "data-root": "$docker_target_dir"
}
EOF
    else
        if command -v python3 &>/dev/null; then
            python3 -c "import json, os; p='$daemon_json'; d=json.load(open(p)) if os.path.exists(p) else {}; d['data-root']='$docker_target_dir'; json.dump(d, open(p,'w'), indent=2)" 2>/dev/null || true
        else
            sed -i '1s/{/{\n  "data-root": "'"${docker_target_dir//\//\\/}"'",/' "$daemon_json" 2>/dev/null || true
        fi
    fi

    if systemctl is-active docker &>/dev/null; then
        info "Restarting Docker service with new data-root..."
        systemctl restart docker || true
    fi
    success "Docker configured to store all container volumes and images on $docker_target_dir"
}

# 6. Generate .env and compose.yml
write_configuration() {
    local env_file="$INSTALL_DIR/.env"
    local compose_file="$INSTALL_DIR/compose.yml"

    if [[ ! -f "$env_file" ]]; then
        info "Generating initial environment configuration ($env_file)..."
        local pg_pass
        pg_pass=$(openssl rand -hex 16 2>/dev/null || date +%s%N | sha256sum | head -c 32)
        local jwt_secret
        jwt_secret=$(openssl rand -hex 32 2>/dev/null || date +%s%N | sha256sum | head -c 64)
        local secrets_key
        secrets_key=$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')

        cat << EOF > "$env_file"
# ==============================================================================
# AutoHost Self-Hosted Environment Variables
# Auto-generated on $(date -u +"%Y-%m-%dT%H:%M:%SZ")
# ==============================================================================

POSTGRES_USER=autohost
POSTGRES_PASSWORD=${pg_pass}
POSTGRES_DB=autohost

JWT_SECRET=${jwt_secret}
# Encrypts stored credentials (connectors). Do not change it once set: what it encrypted becomes unreadable.
SECRETS_ENCRYPTION_KEY=${secrets_key}

# Release of the panel (API + web); the installer sets it, or change it and run: docker compose pull && docker compose up -d
AUTOHOST_VERSION=${AUTOHOST_VERSION}

ALLOW_REGISTRATION=false
# Email verification for new accounts: set SMTP_* and FRONTEND_URL (the panel address in the links).
# Some clouds block SMTP ports 25/465/587 (DigitalOcean does): use a provider on port 2525.
REQUIRE_EMAIL_VERIFICATION=false
FRONTEND_URL=
SMTP_HOST=
SMTP_PORT=587
SMTP_USERNAME=
SMTP_PASSWORD=
SMTP_FROM=
# Experimental features (comma-separated, or "all"): clusters = Docker Swarm and database clusters
EXPERIMENTAL_FEATURES=
# One Cloudflare Tunnel on this server (admin's account) for every node; off = nodes run their own tunnel
CLOUDFLARE_SERVER_TUNNEL_ENABLED=${CLOUDFLARE_SERVER_TUNNEL_ENABLED:-false}
AUTO_ENROLL_LOCAL_NODE=true

# Master Node Identity & Tailscale VPN
LOCAL_NODE_HOSTNAME=${NODE_HOSTNAME}
LOCAL_NODE_IP=${HOST_IP}
LOCAL_NODE_IP_VPN=${TAILSCALE_IP}

AUTOHOST_STORAGE_DIR=${STORAGE_DIR}
AUTOHOST_LOCAL_AGENT_DIR=${AGENT_DIR}
LOCAL_AGENT_GRPC_ADDRESS=127.0.0.1:9090

API_PORT=8080
GRPC_PORT=9090
WEB_PORT=3000

# Public web & API URL (Prioritizes Tailscale VPN IP for remote node pairing)
NEXT_PUBLIC_API_URL=http://${API_ADVERTISED_IP}:8080
EOF
        chmod 600 "$env_file"
        success "Generated fresh secrets in $env_file"
    else
        info "Preserving existing $env_file (syncing node hostname and Tailscale IP)"
        set_env AUTOHOST_VERSION "$AUTOHOST_VERSION" "$env_file"
        if [[ -n "$CLOUDFLARE_SERVER_TUNNEL_ENABLED" ]]; then
            set_env CLOUDFLARE_SERVER_TUNNEL_ENABLED "$CLOUDFLARE_SERVER_TUNNEL_ENABLED" "$env_file"
        fi
        # An empty key never encrypted anything, so it is safe to set one now.
        if ! grep -q "^SECRETS_ENCRYPTION_KEY=." "$env_file"; then
            set_env SECRETS_ENCRYPTION_KEY "$(openssl rand -hex 32 2>/dev/null || head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')" "$env_file"
        fi
        if ! grep -q "^AUTOHOST_STORAGE_DIR=" "$env_file"; then
            echo "AUTOHOST_STORAGE_DIR=${STORAGE_DIR}" >> "$env_file"
        else
            sed -i "s|^AUTOHOST_STORAGE_DIR=.*|AUTOHOST_STORAGE_DIR=${STORAGE_DIR}|" "$env_file"
        fi
        if ! grep -q "^LOCAL_NODE_HOSTNAME=" "$env_file"; then
            echo "LOCAL_NODE_HOSTNAME=${NODE_HOSTNAME}" >> "$env_file"
        else
            sed -i "s|^LOCAL_NODE_HOSTNAME=.*|LOCAL_NODE_HOSTNAME=${NODE_HOSTNAME}|" "$env_file"
        fi
        if ! grep -q "^LOCAL_NODE_IP=" "$env_file"; then
            echo "LOCAL_NODE_IP=${HOST_IP}" >> "$env_file"
        else
            sed -i "s|^LOCAL_NODE_IP=.*|LOCAL_NODE_IP=${HOST_IP}|" "$env_file"
        fi
        if ! grep -q "^LOCAL_NODE_IP_VPN=" "$env_file"; then
            echo "LOCAL_NODE_IP_VPN=${TAILSCALE_IP}" >> "$env_file"
        else
            sed -i "s|^LOCAL_NODE_IP_VPN=.*|LOCAL_NODE_IP_VPN=${TAILSCALE_IP}|" "$env_file"
        fi
        if [[ -n "$TAILSCALE_IP" ]]; then
            sed -i "s|^NEXT_PUBLIC_API_URL=http://127.0.0.1:8080|NEXT_PUBLIC_API_URL=http://${TAILSCALE_IP}:8080|" "$env_file"
            sed -i "s|^NEXT_PUBLIC_API_URL=http://localhost:8080|NEXT_PUBLIC_API_URL=http://${TAILSCALE_IP}:8080|" "$env_file"
        fi
    fi

    info "Downloading the Docker Compose file of ${AUTOHOST_VERSION} ($compose_file)..."
    local compose_url="https://github.com/${REPO_API}/releases/download/${AUTOHOST_VERSION}/docker-compose.selfhosted.yml"
    if ! curl -fsSL "$compose_url" -o "$compose_file.new"; then
        rm -f "$compose_file.new"
        error "Could not download $compose_url"
        exit 1
    fi
    mv "$compose_file.new" "$compose_file"
}

# 7. Start Docker Compose Stack
start_compose() {
    info "Pulling and launching AutoHost Cloud containers..."
    cd "$INSTALL_DIR"
    $DOCKER_COMPOSE_CMD pull
    $DOCKER_COMPOSE_CMD up -d

    info "Waiting for AutoHost API to initialize and generate local node credentials..."
    local attempts=0
    local max_attempts=30
    while [[ $attempts -lt $max_attempts ]]; do
        if [[ -f "$AGENT_DIR/agent.yaml" ]]; then
            # Ensure agent.yaml has proper keys (agent_token and api_url)
            if grep -q "^api_token:" "$AGENT_DIR/agent.yaml" && ! grep -q "^agent_token:" "$AGENT_DIR/agent.yaml"; then
                sed -i 's/^api_token:/agent_token:/' "$AGENT_DIR/agent.yaml"
            fi
            if ! grep -q "^api_url:" "$AGENT_DIR/agent.yaml"; then
                sed -i '/^grpc_address:/i api_url: "http://127.0.0.1:8080"' "$AGENT_DIR/agent.yaml"
            fi
            if ! grep -q "^storage_dir:" "$AGENT_DIR/agent.yaml"; then
                echo "storage_dir: \"$STORAGE_DIR\"" >> "$AGENT_DIR/agent.yaml"
            fi
            if ! grep -q "^shared_dir:" "$AGENT_DIR/agent.yaml"; then
                echo "shared_dir: \"$STORAGE_DIR/shared\"" >> "$AGENT_DIR/agent.yaml"
            fi
            success "Local node credentials and mTLS certificates verified in $AGENT_DIR/agent.yaml"
            return 0
        fi
        sleep 2
        attempts=$((attempts + 1))
    done

    warn "Timed out waiting for $AGENT_DIR/agent.yaml (will continue setup and agent will auto-reconnect once generated)"
}

# 8. Install & Configure Host Agent
install_agent() {
    info "Configuring AutoHost Agent on host..."

    # The installer's own binary is replaced when it is not the wanted release; one installed elsewhere
    # (e.g. built from source) is left alone.
    local agent_bin="/usr/local/bin/autohost-agent"
    local agent_updated=false
    local current=""
    [[ -x "$agent_bin" ]] && current=$("$agent_bin" --version 2>/dev/null | awk '{print $2}' || true)
    if [[ ! -x "$agent_bin" ]] && command -v autohost-agent &>/dev/null; then
        agent_bin="$(command -v autohost-agent)"
        info "Found existing agent binary at $agent_bin"
    elif [[ -n "$current" && "${current#v}" == "${AGENT_VERSION#v}" ]]; then
        info "autohost-agent ${AGENT_VERSION} is already installed"
    else
            info "Downloading autohost-agent ${AGENT_VERSION} ($ARCH)..."
            local tmp_dir
            tmp_dir=$(mktemp -d)
            local asset="autohost-agent-linux-${ARCH}"
            local base="https://github.com/${REPO_AGENT}/releases/download/${AGENT_VERSION}"
            # GoReleaser names the checksums file without the "v".
            if curl -fsSL "$base/$asset" -o "$tmp_dir/$asset" &&
                curl -fsSL "$base/checksums_${AGENT_VERSION#v}.txt" -o "$tmp_dir/checksums.txt"; then
                local expected actual
                expected=$(grep -E "[[:space:]]${asset}\$" "$tmp_dir/checksums.txt" | awk '{print $1}' || true)
                actual=$(sha256sum "$tmp_dir/$asset" | awk '{print $1}')
                if [[ -n "$expected" && "$expected" == "$actual" ]]; then
                    install -m 755 "$tmp_dir/$asset" /usr/local/bin/autohost-agent
                    agent_bin="/usr/local/bin/autohost-agent"
                    agent_updated=true
                else
                    rm -rf "$tmp_dir"
                    error "The agent's checksum does not match its release: not installing it."
                    exit 1
                fi
            else
                warn "Could not download autohost-agent ${AGENT_VERSION} for ${ARCH}."
                warn "If compiling from source, place the binary in /usr/local/bin/autohost-agent."
            fi
            rm -rf "$tmp_dir"
    fi

    # Setup systemd service
    info "Setting up systemd service /etc/systemd/system/autohost-agent.service..."
    cat << EOF > /etc/systemd/system/autohost-agent.service
[Unit]
Description=AutoHost Monitoring Agent
After=network.target docker.service
Wants=network.target

[Service]
Type=simple
ExecStart=${agent_bin} ${AGENT_DIR}/agent.yaml
Restart=always
RestartSec=5s
KillMode=process

[Install]
WantedBy=multi-user.target
EOF

    systemctl daemon-reload
    if [[ "$agent_updated" == true ]] && systemctl is-active --quiet autohost-agent; then
        systemctl restart autohost-agent
    fi
    if systemctl enable --now autohost-agent; then
        success "autohost-agent service enabled and started."
    else
        warn "Could not start autohost-agent service. Run 'journalctl -u autohost-agent -e' for details."
    fi
}

# 9. Main function
main() {
    banner
    check_root
    detect_arch
    resolve_versions
    detect_ip
    detect_storage
    check_dependencies
    setup_directories
    configure_docker_storage
    write_configuration
    start_compose
    install_agent

    echo ""
    echo -e "${GREEN}${BOLD}========================================================================${NC}"
    echo -e "${GREEN}${BOLD}       🎉 AutoHost Self-Hosted Stack Installed Successfully!           ${NC}"
    echo -e "${GREEN}${BOLD}========================================================================${NC}"
    echo ""
    echo -e "  ${BOLD}Node Name:${NC}          ${GREEN}${NODE_HOSTNAME}${NC}"
    echo -e "  ${BOLD}Web Dashboard:${NC}      ${BLUE}http://${API_ADVERTISED_IP}:3000${NC}"
    echo -e "  ${BOLD}API Endpoint:${NC}       ${BLUE}http://${API_ADVERTISED_IP}:8080${NC}"
    if [[ -n "$TAILSCALE_IP" ]]; then
        echo -e "  ${BOLD}Tailscale VPN IP:${NC}   ${GREEN}${TAILSCALE_IP}${NC} (configured for remote node pairing)"
    fi
    echo -e "  ${BOLD}Host LAN IP:${NC}        ${HOST_IP}"
    echo -e "  ${BOLD}Storage Path:${NC}       ${GREEN}${STORAGE_DIR}${NC}"
    if [[ "$STORAGE_DIR" != "/var/lib/autohost" ]]; then
        echo -e "  ${BOLD}Docker Data-Root:${NC}   ${GREEN}${STORAGE_DIR}/docker${NC} (configured on high-capacity disk)"
    fi
    echo -e "  ${BOLD}gRPC Port:${NC}          9090"
    echo -e "  ${BOLD}Configuration:${NC}      $INSTALL_DIR/compose.yml"
    echo -e "  ${BOLD}Local Node Agent:${NC}   $AGENT_DIR/agent.yaml (systemd: autohost-agent)"
    echo ""
    echo -e "${YELLOW}Next Steps:${NC}"
    echo -e "  1. Open ${BOLD}http://${API_ADVERTISED_IP}:3000${NC} in your browser."
    echo -e "  2. Complete the First-Run Setup to create your Administrator account."
    echo -e "  3. Your local node ${BOLD}(${NODE_HOSTNAME})${NC} will automatically show ${GREEN}${BOLD}Online${NC} in the dashboard."
    echo ""
    echo -e "To manage containers:  ${BOLD}cd $INSTALL_DIR && $DOCKER_COMPOSE_CMD ps${NC}"
    echo -e "To view agent logs:    ${BOLD}journalctl -u autohost-agent -f${NC}"
    echo -e "To upgrade:            run this installer again (it keeps $INSTALL_DIR/.env)"
    echo -e "${GREEN}${BOLD}========================================================================${NC}"
}

main "$@"

