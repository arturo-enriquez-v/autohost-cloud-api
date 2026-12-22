#!/usr/bin/env bash
# ==============================================================================
# AutoHost Self-Hosted 1-Click Installer
# Installs Docker Compose stack (Postgres + API + Web) and the host Agent
#
#   curl -fsSL https://github.com/arturo-enriquez-v/autohost-cloud-api/releases/latest/download/install.sh | sudo bash
#
# Running it again upgrades to the latest release and keeps the existing .env; a setting given as a
# variable on a re-run changes it there. Every option is a variable, so it also works unattended:
#
#   AUTOHOST_PROFILE=production  Asks, in a terminal, for what a public server needs and is not given:
#                      domains (HTTPS), registration, email, features and subscriptions. Asked on a new
#                      install, or on a re-run with AUTOHOST_RECONFIGURE=true. AUTOHOST_NONINTERACTIVE=true
#                      never asks.
#   AUTOHOST_CHANNEL=develop     Images and compose files of the develop branch (testing); default: stable
#   AUTOHOST_VERSION   Release of the panel (API + web), e.g. v1.0.0; default: the latest (develop: develop)
#   AGENT_VERSION      Release of the agent, e.g. v1.18.0; default: the latest (develop: the newest
#                      pre-release, when GitHub's API answers)
#
#   PANEL_DOMAIN, API_DOMAIN     HTTPS with Caddy and Let's Encrypt (ports 80 and 443); the panel and the API
#                      then listen on 127.0.0.1 only and gRPC stays on API_DOMAIN:9090 for agents.
#                      ACME_EMAIL is the address Let's Encrypt writes to.
#   ALLOW_REGISTRATION, REQUIRE_EMAIL_VERIFICATION (true/false), SMTP_HOST, SMTP_PORT, SMTP_USERNAME,
#                      SMTP_PASSWORD, SMTP_FROM: sign-up and email (DigitalOcean blocks 25/465/587: use 2525)
#   EXPERIMENTAL_FEATURES        e.g. clusters, or all
#   API_DOCS_ENABLED=true        Serve the API reference at /docs
#   CLOUDFLARE_SERVER_TUNNEL_ENABLED=true
#                      Run one Cloudflare Tunnel on this server with the admin's Cloudflare account, for the
#                      containers of every node. Off by default: each node can run its own tunnel from its
#                      Proxy page.
#   BILLING_ENABLED=true         Subscriptions with Stripe (the private autohost-billing image). Needs
#                      PANEL_DOMAIN, BILLING_DOMAIN, STRIPE_SECRET_KEY, STRIPE_WEBHOOK_SECRET, PLAN_PRICES
#                      (pro=price_...,team=price_...) and optionally FALLBACK_PLAN and BILLING_VERSION;
#                      GHCR_USER and GHCR_TOKEN (read:packages) log Docker in to ghcr.io to pull it.
# ==============================================================================

set -euo pipefail

REPO_API="arturo-enriquez-v/autohost-cloud-api"
REPO_AGENT="arturo-enriquez-v/autohost-agent"
INSTALL_DIR="${AUTOHOST_INSTALL_DIR:-/opt/autohost}"
ENV_FILE="$INSTALL_DIR/.env"
AUTOHOST_VERSION="${AUTOHOST_VERSION:-}"
AGENT_VERSION="${AGENT_VERSION:-}"
GHCR_USER="${GHCR_USER:-}"
GHCR_TOKEN="${GHCR_TOKEN:-}"
CADDYFILE_CHANGED=false

# Settings kept in the .env. Empty = keep what the .env says, or ask (production profile), or the default.
SETTINGS=(
    AUTOHOST_PROFILE AUTOHOST_CHANNEL
    PANEL_DOMAIN API_DOMAIN ACME_EMAIL
    ALLOW_REGISTRATION REQUIRE_EMAIL_VERIFICATION
    SMTP_HOST SMTP_PORT SMTP_USERNAME SMTP_PASSWORD SMTP_FROM
    EXPERIMENTAL_FEATURES API_DOCS_ENABLED CLOUDFLARE_SERVER_TUNNEL_ENABLED
    BILLING_ENABLED BILLING_DOMAIN BILLING_VERSION
    STRIPE_SECRET_KEY STRIPE_WEBHOOK_SECRET PLAN_PRICES FALLBACK_PLAN
)
for _key in "${SETTINGS[@]}"; do
    printf -v "$_key" '%s' "${!_key:-}"
done
unset _key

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

# newest_tag REPO: the newest release, pre-releases included (one api.github.com request).
newest_tag() {
    local body tag
    body=$(curl -fsSL "https://api.github.com/repos/$1/releases?per_page=1" 2>/dev/null) || return 1
    tag=$(sed -nE 's/.*"tag_name"[[:space:]]*:[[:space:]]*"([^"]+)".*/\1/p' <<<"$body" | head -n1)
    [[ -n "$tag" ]] && echo "$tag"
}

resolve_versions() {
    if [[ -z "$AUTOHOST_VERSION" ]]; then
        if [[ "$AUTOHOST_CHANNEL" == "develop" ]]; then
            AUTOHOST_VERSION="develop"
        else
            AUTOHOST_VERSION=$(latest_tag "$REPO_API") || {
                error "Could not find the latest AutoHost release. Set AUTOHOST_VERSION (e.g. v1.0.0) and retry."
                exit 1
            }
        fi
    fi
    if [[ -z "$AGENT_VERSION" && "$AUTOHOST_CHANNEL" == "develop" ]]; then
        if AGENT_VERSION=$(newest_tag "$REPO_AGENT"); then
            info "Develop channel: using the newest agent release, ${AGENT_VERSION}"
        else
            AGENT_VERSION=""
            warn "Could not list the agent's pre-releases; using the latest stable one (set AGENT_VERSION to choose)."
        fi
    fi
    if [[ -z "$AGENT_VERSION" ]]; then
        AGENT_VERSION=$(latest_tag "$REPO_AGENT") || {
            error "Could not find the latest agent release. Set AGENT_VERSION (e.g. v1.18.0) and retry."
            exit 1
        }
    fi
    info "Installing AutoHost ${AUTOHOST_VERSION} (${AUTOHOST_CHANNEL} channel) with agent ${AGENT_VERSION}"
}

# set_env KEY VALUE FILE: replaces KEY's line, or appends it. Values with characters compose would read
# differently (spaces, #, $, quotes...) are written single-quoted, which compose takes literally.
set_env() {
    local key=$1 val=$2 file=$3
    if [[ "$val" == *\'* ]]; then
        error "$key cannot contain a single quote"
        exit 1
    fi
    if [[ -n "$val" && ! "$val" =~ ^[A-Za-z0-9_./:@,=+-]+$ ]]; then
        val="'$val'"
    fi
    if grep -q "^${key}=" "$file"; then
        K="$key" V="$val" awk 'BEGIN { k = ENVIRON["K"] "="; v = ENVIRON["V"] }
            index($0, k) == 1 { print k v; next } { print }' "$file" > "$file.tmp"
        cat "$file.tmp" > "$file"
        rm -f "$file.tmp"
    else
        printf '%s=%s\n' "$key" "$val" >> "$file"
    fi
}

# env_get KEY: KEY's value in the existing .env, without the quotes around it.
env_get() {
    [[ -f "$ENV_FILE" ]] || return 0
    local line
    line=$(grep -m1 "^$1=" "$ENV_FILE" 2>/dev/null || true)
    line="${line#*=}"
    if [[ "$line" == \'*\' || "$line" == \"*\" ]]; then
        line="${line:1:${#line}-2}"
    fi
    printf '%s' "$line"
}

# 2c. Settings: a variable given wins, then the answer to a question (production profile, in a terminal),
# then the .env, then the default.
can_prompt() {
    [[ "${AUTOHOST_NONINTERACTIVE:-}" != "true" ]] && { : </dev/tty; } 2>/dev/null
}

# ask VAR LABEL DEFAULT [secret]: fills VAR unless it was given; an empty LABEL never asks.
ask() {
    local var=$1 label=$2 def=$3 secret=${4:-} reply="" shown
    [[ -n "${!var}" ]] && return 0
    local current
    current=$(env_get "$var")
    [[ -n "$current" ]] && def="$current"
    if [[ "$ASK" == true && -n "$label" ]]; then
        shown="$def"
        [[ -n "$secret" && -n "$def" ]] && shown="keep the current one"
        if [[ -n "$secret" ]]; then
            read -r -s -p "  ${label}${shown:+ [$shown]}: " reply </dev/tty || true
            echo >&2
        else
            read -r -p "  ${label}${shown:+ [$shown]}: " reply </dev/tty || true
        fi
    fi
    printf -v "$var" '%s' "${reply:-$def}"
}

# ask_bool VAR LABEL DEFAULT: like ask, for true/false (y/n accepted).
ask_bool() {
    local var=$1
    while true; do
        ask "$@"
        case "${!var}" in
            true|y|Y|yes) printf -v "$var" true; return 0 ;;
            false|n|N|no) printf -v "$var" false; return 0 ;;
        esac
        if [[ "$ASK" != true ]]; then
            error "$var must be true or false"
            exit 1
        fi
        echo "  Answer y or n." >&2
        printf -v "$var" ''
    done
}

# second-level default for a subdomain: panel.example.com -> api.example.com; example.com -> api.example.com
sibling_domain() {
    local base="$2"
    [[ "$base" == *.*.* ]] && base="${base#*.}"
    echo "$1.$base"
}

valid_domain() {
    [[ "$1" =~ ^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,63}$ ]]
}

ghcr_logged_in() {
    [[ -f /root/.docker/config.json ]] && grep -q '"ghcr.io"' /root/.docker/config.json
}

configure_settings() {
    FRESH=false
    [[ -f "$ENV_FILE" ]] || FRESH=true
    ASK=false

    ask AUTOHOST_PROFILE "" standard
    ask AUTOHOST_CHANNEL "" stable
    case "$AUTOHOST_PROFILE" in standard|production) ;; *) error "AUTOHOST_PROFILE must be standard or production"; exit 1 ;; esac
    case "$AUTOHOST_CHANNEL" in stable|develop) ;; *) error "AUTOHOST_CHANNEL must be stable or develop"; exit 1 ;; esac

    if [[ "$AUTOHOST_PROFILE" == "production" ]] && { [[ "$FRESH" == true ]] || [[ "${AUTOHOST_RECONFIGURE:-}" == "true" ]]; } && can_prompt; then
        ASK=true
        echo ""
        echo -e "${BOLD}Production setup${NC} (Enter keeps the value in brackets)"
    fi

    [[ "$ASK" == true ]] && echo -e "${BOLD}HTTPS${NC}" >&2
    ask PANEL_DOMAIN "Panel domain, e.g. panel.example.com (empty = no HTTPS, ports 3000/8080)" ""
    if [[ -n "$PANEL_DOMAIN" ]]; then
        valid_domain "$PANEL_DOMAIN" || { error "PANEL_DOMAIN is not a domain name: $PANEL_DOMAIN"; exit 1; }
        ask API_DOMAIN "API domain (also gRPC on :9090 for agents; DNS only, not proxied)" "$(sibling_domain api "$PANEL_DOMAIN")"
        valid_domain "$API_DOMAIN" || { error "API_DOMAIN is not a domain name: $API_DOMAIN"; exit 1; }
        [[ "$API_DOMAIN" != "$PANEL_DOMAIN" ]] || { error "API_DOMAIN must differ from PANEL_DOMAIN"; exit 1; }
        ask ACME_EMAIL "Email for Let's Encrypt notices (optional)" ""
    else
        ask API_DOMAIN "" ""
        ask ACME_EMAIL "" ""
    fi

    [[ "$ASK" == true ]] && echo -e "${BOLD}Accounts and email${NC}" >&2
    ask_bool ALLOW_REGISTRATION "Allow anyone to sign up? (y/n)" false
    ask_bool REQUIRE_EMAIL_VERIFICATION "Require email verification for new accounts? (y/n)" "$([[ "$ASK" == true ]] && echo "$ALLOW_REGISTRATION" || echo false)"
    ask SMTP_HOST "SMTP host (empty = no email)" ""
    if [[ -n "$SMTP_HOST" ]]; then
        ask SMTP_PORT "SMTP port (DigitalOcean blocks 25/465/587)" 2525
        ask SMTP_USERNAME "SMTP username" ""
        ask SMTP_PASSWORD "SMTP password" "" secret
        ask SMTP_FROM "Sender address, e.g. AutoHost <noreply@example.com>" ""
    else
        ask SMTP_PORT "" 587
        for _key in SMTP_USERNAME SMTP_PASSWORD SMTP_FROM; do ask "$_key" "" ""; done
    fi
    if [[ "$REQUIRE_EMAIL_VERIFICATION" == "true" ]]; then
        if [[ -z "$SMTP_HOST" || -z "$SMTP_FROM" ]]; then
            error "REQUIRE_EMAIL_VERIFICATION=true needs SMTP_HOST and SMTP_FROM (the API does not start without them)"
            exit 1
        fi
        if [[ -z "$PANEL_DOMAIN" && -z "$(env_get FRONTEND_URL)" ]]; then
            error "REQUIRE_EMAIL_VERIFICATION=true needs PANEL_DOMAIN (or FRONTEND_URL in $ENV_FILE) for the links"
            exit 1
        fi
    fi

    [[ "$ASK" == true ]] && echo -e "${BOLD}Features${NC}" >&2
    ask EXPERIMENTAL_FEATURES "Experimental features (clusters, all, or empty)" ""
    ask_bool CLOUDFLARE_SERVER_TUNNEL_ENABLED "One Cloudflare Tunnel on this server for every node? (y/n; nodes can run their own)" false
    ask_bool API_DOCS_ENABLED "Serve the API reference at /docs? (y/n)" false

    if [[ -n "$PANEL_DOMAIN" ]]; then
        [[ "$ASK" == true ]] && echo -e "${BOLD}Subscriptions (Stripe)${NC}" >&2
        ask_bool BILLING_ENABLED "Charge for plans with Stripe? (y/n; hosted version only)" false
    else
        ask_bool BILLING_ENABLED "" false
        if [[ "$BILLING_ENABLED" == "true" ]]; then
            error "BILLING_ENABLED=true needs PANEL_DOMAIN: Stripe and the billing pages need HTTPS"
            exit 1
        fi
    fi
    if [[ "$BILLING_ENABLED" == "true" ]]; then
        ask BILLING_DOMAIN "Billing domain" "$(sibling_domain billing "$PANEL_DOMAIN")"
        valid_domain "$BILLING_DOMAIN" || { error "BILLING_DOMAIN is not a domain name: $BILLING_DOMAIN"; exit 1; }
        ask BILLING_VERSION "Billing image tag" "$([[ "$AUTOHOST_CHANNEL" == develop ]] && echo develop || echo latest)"
        ask STRIPE_SECRET_KEY "Stripe secret key (sk_... or rk_...)" "" secret
        [[ "$ASK" == true ]] && echo "  Stripe webhook endpoint: https://${BILLING_DOMAIN}/webhooks/stripe (events checkout.session.completed, customer.subscription.*)" >&2
        ask STRIPE_WEBHOOK_SECRET "Its signing secret (whsec_...)" "" secret
        ask PLAN_PRICES "Plans and their Stripe prices, e.g. pro=price_123,team=price_456" ""
        ask FALLBACK_PLAN "Plan when a subscription ends (empty = the API's default)" ""
        [[ "$STRIPE_SECRET_KEY" =~ ^(sk|rk)_ ]] || { error "STRIPE_SECRET_KEY must start with sk_ or rk_"; exit 1; }
        [[ "$STRIPE_WEBHOOK_SECRET" == whsec_* ]] || { error "STRIPE_WEBHOOK_SECRET must start with whsec_"; exit 1; }
        [[ "$PLAN_PRICES" =~ ^[a-z0-9_-]+=price_[A-Za-z0-9]+(,[a-z0-9_-]+=price_[A-Za-z0-9]+)*$ ]] ||
            { error "PLAN_PRICES must look like pro=price_123,team=price_456"; exit 1; }
        if [[ -z "$GHCR_TOKEN" ]] && ! ghcr_logged_in; then
            if [[ "$ASK" == true ]]; then
                echo "  The billing image is private: a GitHub token with read:packages pulls it." >&2
                ask GHCR_USER "GitHub user" ""
                ask GHCR_TOKEN "GitHub token" "" secret
            fi
            [[ -n "$GHCR_TOKEN" ]] || { error "BILLING_ENABLED=true needs GHCR_USER and GHCR_TOKEN (read:packages) to pull the billing image"; exit 1; }
        fi
        if [[ -n "$GHCR_TOKEN" && -z "$GHCR_USER" ]]; then
            error "GHCR_TOKEN needs GHCR_USER (the GitHub user the token belongs to)"
            exit 1
        fi
    else
        ask BILLING_DOMAIN "" ""
        ask BILLING_VERSION "" ""
        for _key in STRIPE_SECRET_KEY STRIPE_WEBHOOK_SECRET PLAN_PRICES FALLBACK_PLAN; do ask "$_key" "" ""; done
    fi
    [[ "$ASK" == true ]] && echo ""
    return 0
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

    apply_settings "$env_file"
    download_compose_files
    write_caddyfile
}

rand_hex() {
    openssl rand -hex "$1" 2>/dev/null || head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'
}

# The settings, and what follows from them: public URLs, bind addresses and the compose files in use.
apply_settings() {
    local env_file=$1 key files="compose.yml" grpc_port
    for key in "${SETTINGS[@]}"; do
        set_env "$key" "${!key}" "$env_file"
    done
    grpc_port=$(env_get GRPC_PORT)
    if [[ -n "$PANEL_DOMAIN" ]]; then
        set_env FRONTEND_URL "https://${PANEL_DOMAIN}" "$env_file"
        set_env API_PUBLIC_URL "https://${API_DOMAIN}" "$env_file"
        set_env NEXT_PUBLIC_API_URL "https://${API_DOMAIN}" "$env_file"
        set_env GRPC_ADDRESS "${API_DOMAIN}:${grpc_port:-9090}" "$env_file"
        set_env COOKIE_SECURE true "$env_file"
        # Only Caddy reaches the panel and the API; agents still dial gRPC directly.
        set_env API_BIND_ADDR 127.0.0.1 "$env_file"
        set_env WEB_BIND_ADDR 127.0.0.1 "$env_file"
        files+=":compose.caddy.yml"
    elif [[ "$(env_get COMPOSE_FILE)" == *compose.caddy.yml* ]]; then
        # The domain was removed: listen on every address again.
        set_env API_BIND_ADDR 0.0.0.0 "$env_file"
        set_env WEB_BIND_ADDR 0.0.0.0 "$env_file"
        set_env COOKIE_SECURE false "$env_file"
    fi
    if [[ "$BILLING_ENABLED" == "true" ]]; then
        [[ -n "$(env_get BILLING_SERVICE_TOKEN)" ]] || set_env BILLING_SERVICE_TOKEN "$(rand_hex 32)" "$env_file"
        [[ -n "$(env_get BILLING_DB_PASSWORD)" ]] || set_env BILLING_DB_PASSWORD "$(rand_hex 16)" "$env_file"
        set_env BILLING_URL "https://${BILLING_DOMAIN}" "$env_file"
        files+=":compose.billing.yml"
    else
        set_env BILLING_URL "" "$env_file"
    fi
    set_env COMPOSE_FILE "$files" "$env_file"
}

# The compose files of the release (or of the develop branch). The overlays are fetched even when unused,
# so that a later re-run can turn them on; a release older than them simply lacks them.
download_compose_files() {
    local base name src
    if [[ "$AUTOHOST_CHANNEL" == "develop" ]]; then
        base="https://raw.githubusercontent.com/${REPO_API}/develop"
    else
        base="https://github.com/${REPO_API}/releases/download/${AUTOHOST_VERSION}"
    fi
    info "Downloading the Docker Compose files of ${AUTOHOST_VERSION}..."
    for name in compose.yml compose.caddy.yml compose.billing.yml; do
        case "$name" in
            compose.yml) src="docker-compose.selfhosted.yml" ;;
            *) src="docker-compose.${name#compose.}" ;;
        esac
        if curl -fsSL "$base/$src" -o "$INSTALL_DIR/$name.new"; then
            mv "$INSTALL_DIR/$name.new" "$INSTALL_DIR/$name"
            continue
        fi
        rm -f "$INSTALL_DIR/$name.new"
        if [[ "$name" == "compose.yml" ]] || [[ "$(env_get COMPOSE_FILE)" == *"$name"* ]]; then
            error "Could not download $base/$src"
            exit 1
        fi
    done
}

# Caddyfile for compose.caddy.yml. Written in place (not replaced) so the bind mount sees the change.
write_caddyfile() {
    [[ -n "$PANEL_DOMAIN" ]] || return 0
    local file="$INSTALL_DIR/Caddyfile"
    {
        echo "# Generated by the AutoHost installer from PANEL_DOMAIN, API_DOMAIN and BILLING_DOMAIN in .env;"
        echo "# a re-run rewrites it."
        if [[ -n "$ACME_EMAIL" ]]; then
            printf '{\n\temail %s\n}\n\n' "$ACME_EMAIL"
        fi
        printf '%s {\n\tencode zstd gzip\n\treverse_proxy web:3000\n}\n\n' "$PANEL_DOMAIN"
        printf '%s {\n\treverse_proxy api:8080\n}\n' "$API_DOMAIN"
        if [[ "$BILLING_ENABLED" == "true" ]]; then
            printf '\n%s {\n\treverse_proxy billing:8090\n}\n' "$BILLING_DOMAIN"
        fi
    } > "$file.new"
    if [[ -f "$file" ]] && cmp -s "$file" "$file.new"; then
        CADDYFILE_CHANGED=false
    else
        CADDYFILE_CHANGED=true
        cat "$file.new" > "$file"
    fi
    rm -f "$file.new"
    chmod 644 "$file"
}

# 6b. Checks before starting: free ports for Caddy and DNS records that point here.
preflight_checks() {
    [[ -n "$PANEL_DOMAIN" ]] || return 0
    if ! grep -qx autohost-caddy <<<"$(docker ps --format '{{.Names}}' 2>/dev/null)"; then
        local busy
        busy=$(ss -Hltn 2>/dev/null | awk '{print $4}' | grep -E ':(80|443)$' || true)
        if [[ -n "$busy" ]]; then
            error "Ports 80/443 are in use on this host (another web server?): $(echo "$busy" | tr '\n' ' ')"
            error "Caddy needs them for HTTPS. Stop that server, or install without PANEL_DOMAIN."
            exit 1
        fi
    fi
    local domain ips
    local domains=("$PANEL_DOMAIN" "$API_DOMAIN")
    [[ "$BILLING_ENABLED" == "true" ]] && domains+=("$BILLING_DOMAIN")
    for domain in "${domains[@]}"; do
        ips=$(getent ahostsv4 "$domain" 2>/dev/null | awk '{print $1}' | sort -u | tr '\n' ' ' || true)
        if [[ -z "$ips" ]]; then
            warn "$domain does not resolve yet: create an A record to ${HOST_IP}. Caddy keeps retrying the certificate."
        elif [[ " $ips" != *" ${HOST_IP} "* ]]; then
            warn "$domain resolves to ${ips}, not to this server (${HOST_IP}). Behind NAT that can be fine;"
            warn "behind Cloudflare's proxy it is not for ${API_DOMAIN}: agents reach gRPC on :9090 there (DNS only)."
        fi
    done
}

# 7. Start Docker Compose Stack
start_compose() {
    info "Pulling and launching AutoHost Cloud containers..."
    cd "$INSTALL_DIR"
    if [[ -n "$GHCR_TOKEN" ]]; then
        info "Logging Docker in to ghcr.io as ${GHCR_USER} (for the billing image)..."
        printf '%s' "$GHCR_TOKEN" | docker login ghcr.io -u "$GHCR_USER" --password-stdin >/dev/null
    fi
    $DOCKER_COMPOSE_CMD pull
    $DOCKER_COMPOSE_CMD up -d
    # Caddy reads its file once: a changed Caddyfile needs a reload.
    if [[ "$CADDYFILE_CHANGED" == true ]] && [[ -n "$PANEL_DOMAIN" ]]; then
        $DOCKER_COMPOSE_CMD exec -T caddy caddy reload --config /etc/caddy/Caddyfile >/dev/null 2>&1 ||
            $DOCKER_COMPOSE_CMD restart caddy
    fi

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
    configure_settings
    resolve_versions
    detect_ip
    detect_storage
    check_dependencies
    setup_directories
    configure_docker_storage
    write_configuration
    preflight_checks
    start_compose
    install_agent

    echo ""
    echo -e "${GREEN}${BOLD}========================================================================${NC}"
    echo -e "${GREEN}${BOLD}       🎉 AutoHost Self-Hosted Stack Installed Successfully!           ${NC}"
    echo -e "${GREEN}${BOLD}========================================================================${NC}"
    echo ""
    local panel_url="http://${API_ADVERTISED_IP}:3000" api_url="http://${API_ADVERTISED_IP}:8080"
    local grpc_addr="${API_ADVERTISED_IP}:9090"
    if [[ -n "$PANEL_DOMAIN" ]]; then
        panel_url="https://${PANEL_DOMAIN}"
        api_url="https://${API_DOMAIN}"
        grpc_addr="${API_DOMAIN}:9090"
    fi
    echo -e "  ${BOLD}Node Name:${NC}          ${GREEN}${NODE_HOSTNAME}${NC}"
    echo -e "  ${BOLD}Channel / Profile:${NC}  ${AUTOHOST_CHANNEL} / ${AUTOHOST_PROFILE} (panel ${AUTOHOST_VERSION}, agent ${AGENT_VERSION})"
    echo -e "  ${BOLD}Web Dashboard:${NC}      ${BLUE}${panel_url}${NC}"
    echo -e "  ${BOLD}API Endpoint:${NC}       ${BLUE}${api_url}${NC}"
    if [[ "$BILLING_ENABLED" == "true" ]]; then
        echo -e "  ${BOLD}Billing:${NC}            ${BLUE}https://${BILLING_DOMAIN}${NC}"
        echo -e "  ${BOLD}Stripe webhook:${NC}     https://${BILLING_DOMAIN}/webhooks/stripe"
        echo -e "                      (events: checkout.session.completed, customer.subscription.*)"
    fi
    if [[ -n "$TAILSCALE_IP" ]]; then
        echo -e "  ${BOLD}Tailscale VPN IP:${NC}   ${GREEN}${TAILSCALE_IP}${NC} (configured for remote node pairing)"
    fi
    echo -e "  ${BOLD}Host LAN IP:${NC}        ${HOST_IP}"
    echo -e "  ${BOLD}Storage Path:${NC}       ${GREEN}${STORAGE_DIR}${NC}"
    if [[ "$STORAGE_DIR" != "/var/lib/autohost" ]]; then
        echo -e "  ${BOLD}Docker Data-Root:${NC}   ${GREEN}${STORAGE_DIR}/docker${NC} (configured on high-capacity disk)"
    fi
    echo -e "  ${BOLD}gRPC (agents):${NC}      ${grpc_addr}"
    echo -e "  ${BOLD}Configuration:${NC}      $INSTALL_DIR/.env (files in use: COMPOSE_FILE)"
    echo -e "  ${BOLD}Local Node Agent:${NC}   $AGENT_DIR/agent.yaml (systemd: autohost-agent)"
    echo ""
    echo -e "${YELLOW}Next Steps:${NC}"
    if [[ -n "$PANEL_DOMAIN" ]]; then
        echo -e "  0. Open ports ${BOLD}80, 443 and 9090${NC} (TCP) in the provider's firewall; 3000 and 8080 stay closed."
        if command -v ufw &>/dev/null && grep -q "Status: active" <<<"$(ufw status 2>/dev/null)"; then
            echo -e "     ufw is active here: ${BOLD}ufw allow 80/tcp && ufw allow 443/tcp && ufw allow 443/udp && ufw allow 9090/tcp${NC}"
        fi
    fi
    echo -e "  1. Open ${BOLD}${panel_url}${NC} in your browser."
    echo -e "  2. Complete the First-Run Setup to create your Administrator account."
    echo -e "  3. Your local node ${BOLD}(${NODE_HOSTNAME})${NC} will automatically show ${GREEN}${BOLD}Online${NC} in the dashboard."
    echo ""
    echo -e "To manage containers:  ${BOLD}cd $INSTALL_DIR && $DOCKER_COMPOSE_CMD ps${NC}"
    echo -e "To view agent logs:    ${BOLD}journalctl -u autohost-agent -f${NC}"
    echo -e "To upgrade:            run this installer again (it keeps $INSTALL_DIR/.env)"
    echo -e "${GREEN}${BOLD}========================================================================${NC}"
}

main "$@"

