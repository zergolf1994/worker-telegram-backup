#!/usr/bin/env bash
# Install the prebuilt GitHub Release as a single systemd service.
set -euo pipefail
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
umask 027

APP=worker-telegram-backup
APP_DIR="/opt/$APP"
BIN="$APP_DIR/$APP"
ENV_FILE="$APP_DIR/.env"
FIREWALL_FILE="$APP_DIR/.dashboard-firewall"
UNIT="$APP.service"
UNIT_PATH="/etc/systemd/system/$UNIT"
RELEASES="https://github.com/zergolf1994/worker-telegram-backup/releases"
port=''
host=''
access=''
mode=''
version=''
uninstall=false
skip_ffmpeg=false
work=''
rollback=false
was_active=false
was_enabled=false

fail() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

usage() {
    cat <<'HELP'
worker-telegram-backup installer for Linux with systemd
  sudo bash install.sh [--public|--private] [--port 8896] [--mode telegram|local] [--version v0.0.6] [--skip-ffmpeg]
  sudo bash install.sh --uninstall

By default, download the latest GitHub Release. Re-run to update.
If missing, try to install FFmpeg and ffprobe for MissAV via apt-get, dnf or yum.
  --public       Listen on all IPv4 interfaces without a password (testing only)
  --private      Listen on 127.0.0.1 only (default on fresh installations)
  --port PORT    Dashboard TCP port (default 8896)
  --mode MODE    telegram (default) or local (disk-only trial)
  --version TAG  Use the specified release tag instead of latest
  --skip-ffmpeg  Do not install the optional FFmpeg package
  --uninstall    Remove service and binary, keep .env and data
  -h, --help     Show this help
HELP
}

check_port() {
    [[ $1 =~ ^[1-9][0-9]{0,4}$ ]] && (( $1 <= 65535 )) || fail 'Port must be an integer from 1 to 65535.'
}

check_mode() {
    [[ $1 == telegram || $1 == local ]] || fail 'Mode must be telegram or local.'
}

parse_args() {
    while (( $# )); do
        case "$1" in
            -h|--help) usage; exit 0 ;;
            --uninstall) uninstall=true; shift ;;
            --skip-ffmpeg) skip_ffmpeg=true; shift ;;
            --public|--private)
                [[ -z $access ]] || fail 'Choose --public or --private, not both.'
                access=$1
                shift ;;
            --port|--mode|--version)
                (( $# >= 2 )) || fail "Missing value for $1"
                case "$1" in
                    --port) check_port "$2"; port=$2 ;;
                    --mode) check_mode "$2"; mode=$2 ;;
                    --version)
                        [[ $2 =~ ^v[0-9][a-zA-Z0-9._+-]*$ ]] || fail 'Expected a release tag such as v0.0.1.'
                        version=$2 ;;
                esac
                shift 2 ;;
            *) fail "Unknown option $1. See --help." ;;
        esac
    done
    if $uninstall && { $skip_ffmpeg || [[ -n $version$port$mode$access ]]; }; then
        fail '--uninstall cannot be combined with install options.'
    fi
}

# Only withdraw a rule that this installation added. Never enable, flush or
# reload the host firewall, and leave pre-existing allowances alone.
close_firewall() {
    [[ -f $FIREWALL_FILE ]] || return 0
    local kind old_port zone status
    read -r kind old_port zone < "$FIREWALL_FILE"
    check_port "$old_port"
    case "$kind" in
        ufw)
            status=$(LC_ALL=C ufw status)
            if grep -Eq "^$old_port/tcp[[:space:]]+ALLOW[[:space:]]+Anywhere[[:space:]]+# $APP[[:space:]]*$" <<< "$status"; then
                ufw --force delete allow proto tcp from 0.0.0.0/0 to any port "$old_port"
            fi ;;
        firewalld)
            if firewall-cmd --permanent --zone="$zone" --query-port="$old_port/tcp" >/dev/null; then
                firewall-cmd --permanent --zone="$zone" --remove-port="$old_port/tcp"
            fi
            if firewall-cmd --zone="$zone" --query-port="$old_port/tcp" >/dev/null; then
                firewall-cmd --zone="$zone" --remove-port="$old_port/tcp"
            fi ;;
        *) fail "Check $FIREWALL_FILE before modifying firewall rules." ;;
    esac
    rm -f -- "$FIREWALL_FILE"
}

open_firewall() {
    local kind old_port zone status
    if [[ -f $FIREWALL_FILE ]]; then
        read -r kind old_port zone < "$FIREWALL_FILE"
        if [[ $old_port == "$port" ]]; then return; fi
        close_firewall
    fi
    if command -v ufw >/dev/null && status=$(LC_ALL=C ufw status) && [[ $status == 'Status: active'* ]]; then
        if grep -Eq "^$port/tcp[[:space:]]+ALLOW[[:space:]]+Anywhere" <<< "$status"; then return; fi
        ufw allow proto tcp from 0.0.0.0/0 to any port "$port" comment "$APP"
        echo "ufw $port" > "$FIREWALL_FILE"
    elif command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
        zone=$(firewall-cmd --get-default-zone)
        if firewall-cmd --zone="$zone" --query-port="$port/tcp" >/dev/null; then return; fi
        if firewall-cmd --permanent --zone="$zone" --query-port="$port/tcp" >/dev/null; then
            firewall-cmd --zone="$zone" --add-port="$port/tcp"
            return
        fi
        firewall-cmd --zone="$zone" --add-port="$port/tcp"
        echo "firewalld $port $zone" > "$FIREWALL_FILE"
        firewall-cmd --permanent --zone="$zone" --add-port="$port/tcp"
    else
        echo "No active UFW or firewalld detected. Check any other firewall for TCP $port."
    fi
}

uninstall_service() {
    if [[ -f $UNIT_PATH ]]; then
        systemctl disable --now "$UNIT"
        rm -f -- "$UNIT_PATH"
        systemctl daemon-reload
    fi
    rm -f -- "$BIN"
    echo "Removed $UNIT and the binary. Kept $ENV_FILE, $APP_DIR/data and the service account."
}

# Never execute the contents of .env.
read_setting() {
    awk -v key="$1" '
        { sub(/^[[:space:]]*/, ""); sub(/^export[[:space:]]+/, "") }
        $0 ~ "^" key "[[:space:]]*=" {
            sub(/^[^=]*=[[:space:]]*/, "")
            sub(/[[:space:]]+#.*/, "")
            sub(/[[:space:]]+$/, "")
            gsub(/^["\047]|["\047]$/, "")
            value=$0
        }
        END { print value }
    ' "$ENV_FILE"
}

prepare_env() {
    local data_dir='./data' preserve=false
    if [[ -f $ENV_FILE ]]; then
        if [[ -z $port && -z $mode && -z $access ]]; then preserve=true; fi
        host=$(read_setting DASHBOARD_HOST)
        if [[ -z $port ]]; then port=$(read_setting DASHBOARD_PORT); fi
        if [[ -z $mode ]]; then mode=$(read_setting BACKUP_MODE); fi
        data_dir=$(read_setting DATA_DIR)
    fi
    port=${port:-8896}
    case "$access" in
        --public)  host=0.0.0.0 ;;
        --private) host=127.0.0.1 ;;
        *)         host=${host:-127.0.0.1} ;;
    esac
    [[ $host == 127.0.0.1 || $host == 0.0.0.0 ]] || fail 'Invalid DASHBOARD_HOST in .env'
    if [[ $host == 0.0.0.0 ]]; then
        echo 'WARNING: Public HTTP without a password. Anyone who can reach this port can manage accounts and delete files.' >&2
    fi
    mode=${mode:-telegram}
    data_dir=${data_dir:-./data}
    check_port "$port"
    check_mode "$mode"
    case "${data_dir%/}" in
        ./data|data|"$APP_DIR/data") ;;
        *) fail "Custom DATA_DIR detected. Check $ENV_FILE before changing storage." ;;
    esac
    if $preserve; then
        cp -- "$ENV_FILE" "$work/env"
        return
    fi
    if [[ -f $ENV_FILE ]]; then
        # Keep unrelated settings, including legacy values used during migration.
        awk '!/^[[:space:]]*(export[[:space:]]+)?(DASHBOARD_HOST|DASHBOARD_PORT|BACKUP_MODE|DATA_DIR)[[:space:]]*=/' \
            "$ENV_FILE" > "$work/env"
    fi
    printf 'BACKUP_MODE=%s\nDASHBOARD_HOST=%s\nDASHBOARD_PORT=%s\nDATA_DIR=%s\n' "$mode" "$host" "$port" "$data_dir" >> "$work/env"
}

download() {
    local asset machine url header
    case "$(uname -m)" in
        x86_64|amd64) asset=linux; machine=3e00 ;;
        aarch64|arm64) asset=linux-arm64; machine=b700 ;;
        *) fail "Unsupported architecture: $(uname -m)" ;;
    esac
    if [[ -n $version ]]; then
        url="$RELEASES/download/$version/$asset"
    else
        url="$RELEASES/latest/download/$asset"
    fi
    echo "Downloading $url"
    curl -q -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 15 \
        --max-time 600 --retry 3 -o "$work/binary" "$url" ||
        fail "Download failed. Check the GitHub Release and asset $asset."
    # Require a little-endian ELF64 executable for the selected architecture.
    header=$(od -An -v -tx1 -N20 "$work/binary" | tr -d '[:space:]')
    [[ $header == 7f454c46020101* && ${header:36:4} == "$machine" ]] ||
        fail "The downloaded file is not a matching Linux binary ($asset)."
}

# FFmpeg is only needed for MissAV. Keep normal backups available if the
# distribution has no FFmpeg package or its package repository is offline.
media_tools_available() {
    command -v ffmpeg >/dev/null && command -v ffprobe >/dev/null
}

ensure_ffmpeg() {
    if $skip_ffmpeg || media_tools_available; then return 0; fi
    echo 'MissAV requires FFmpeg and ffprobe. Checking the system package manager...'
    # Do not pass the installer's restrictive umask or piped input to packages.
    if (
        umask 022
        if command -v apt-get >/dev/null; then
            export DEBIAN_FRONTEND=noninteractive
            apt-get update && apt-get install -y --no-install-recommends --no-remove ffmpeg
        elif command -v dnf >/dev/null; then
            dnf install -y ffmpeg
        elif command -v yum >/dev/null; then
            yum install -y ffmpeg
        else
            exit 1
        fi
    ) </dev/null && media_tools_available; then
        echo 'FFmpeg and ffprobe installed for MissAV.'
    else
        echo 'WARNING: MissAV unavailable. Install ffmpeg and ffprobe in /usr/bin or /usr/local/bin. Other backups can still run.' >&2
    fi
}

prepare_service() {
    if ! id -u "$APP" >/dev/null 2>&1; then
        useradd --system --user-group --no-create-home --home-dir "$APP_DIR/data" \
            --shell /usr/sbin/nologin "$APP"
    fi
    [[ $(id -u "$APP") != 0 && $(id -gn "$APP") == "$APP" ]] ||
        fail "Expected a dedicated non-root user and group named $APP."
    install -d -m 0700 -o "$APP" -g "$APP" "$APP_DIR/data"
    cat > "$work/unit" <<UNITFILE
[Unit]
Description=Telegram Backup Worker
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
User=$APP
Group=$APP
WorkingDirectory=$APP_DIR
Environment="PATH=$PATH"
ExecStart=$BIN serve
Restart=on-failure
RestartSec=5
TimeoutStopSec=120
UMask=0077
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=$APP_DIR/data

[Install]
WantedBy=multi-user.target
UNITFILE
}

healthy() {
    local i response
    for ((i=0; i<25; i++)); do
        if systemctl is-active --quiet "$UNIT" &&
            response=$(curl -q -fs --noproxy '*' --max-time 2 "http://127.0.0.1:$port/health") &&
            [[ $response == *'"status":"ok"'* && $response == *"\"mode\":\"$mode\""* ]]; then
            if [[ $host == 0.0.0.0 && $response != *'"public":true'* ]]; then
                echo 'Public mode requires a worker release with DASHBOARD_HOST support (v0.0.2 or newer).' >&2
                return 1
            fi
            if [[ $host == 127.0.0.1 && $response == *'"public":true'* ]]; then return 1; fi
            return 0
        fi
        sleep 1
    done
    return 1
}

restore() {
    if [[ -f $1 ]]; then cp -p -- "$1" "$2"; else rm -f -- "$2"; fi
}

cleanup() {
    local result=$?
    trap - EXIT
    set +e
    local restore_failed=false
    if $rollback; then
        echo "Activation failed. Restoring previous files. Check journalctl -u $UNIT -n 50" >&2
        systemctl stop "$UNIT" 2>/dev/null
        if ! $was_enabled; then systemctl disable "$UNIT" 2>/dev/null; fi
        restore "$work/old-bin" "$BIN" || restore_failed=true
        restore "$work/old-env" "$ENV_FILE" || restore_failed=true
        restore "$work/old-unit" "$UNIT_PATH" || restore_failed=true
        if $restore_failed; then
            echo "Could not restore all files. Backups retained in $work" >&2
            exit 1
        fi
        systemctl daemon-reload
        if $was_active; then systemctl start "$UNIT"; fi
    fi
    if [[ $work == "$APP_DIR"/.install.* && -d $work ]]; then
        rm -f -- "$work"/{binary,env,unit,old-bin,old-env,old-unit}
        rmdir -- "$work"
    fi
    exit "$result"
}

activate() {
    if [[ -f $BIN ]]; then cp -p -- "$BIN" "$work/old-bin"; fi
    if [[ -f $ENV_FILE ]]; then cp -p -- "$ENV_FILE" "$work/old-env"; fi
    if [[ -f $UNIT_PATH ]]; then
        cp -p -- "$UNIT_PATH" "$work/old-unit"
        if systemctl is-active --quiet "$UNIT"; then was_active=true; fi
        if systemctl is-enabled --quiet "$UNIT"; then was_enabled=true; fi
        systemctl stop "$UNIT"
    fi
    rollback=true
    install -m 0755 -o root -g root "$work/binary" "$BIN"
    install -m 0640 -o root -g "$APP" "$work/env" "$ENV_FILE"
    install -m 0644 -o root -g root "$work/unit" "$UNIT_PATH"
    systemctl daemon-reload
    systemctl start "$UNIT"
    sleep 1
    healthy || fail "Worker did not pass the health check on port $port."
    systemctl enable "$UNIT"
    rollback=false
}

main() {
    parse_args "$@"
    [[ $(uname -s) == Linux ]] || fail 'Linux is required.'
    [[ $EUID -eq 0 ]] || fail 'Run with sudo.'
    [[ -d /run/systemd/system ]] || fail 'A running systemd instance is required.'
    local cmd path
    for cmd in systemctl flock; do
        command -v "$cmd" >/dev/null || fail "Missing command: $cmd"
    done
    exec 9>"/run/$APP.install.lock"
    flock -n 9 || fail 'Another installation is running.'
    for path in "$APP_DIR" "$APP_DIR/data" "$BIN" "$ENV_FILE" "$UNIT_PATH" "$FIREWALL_FILE"; do
        [[ ! -L $path ]] || fail "Refusing symlink: $path"
    done
    if $uninstall; then uninstall_service; close_firewall; return; fi
    for cmd in curl awk od tr install mktemp useradd; do
        command -v "$cmd" >/dev/null || fail "Missing command: $cmd"
    done
    install -d -m 0755 -o root -g root "$APP_DIR"
    work=$(mktemp -d "$APP_DIR/.install.XXXXXXXX")
    trap cleanup EXIT
    prepare_env
    # Closing public access must also work when GitHub is unavailable.
    if [[ $access == --private && -z $version && -f $BIN ]]; then
        cp -- "$BIN" "$work/binary"
    else
        download
        ensure_ffmpeg
    fi
    prepare_service
    activate
    echo "$UNIT is running ($mode) and enabled at boot."
    if [[ $host == 0.0.0.0 ]]; then
        open_firewall
        local ip
        ip=$(hostname -I 2>/dev/null | awk '{for(i=1;i<=NF;i++) if ($i ~ /^[0-9]+\./) {print $i; exit}}' || true)
        echo "Dashboard: http://${ip:-SERVER_IP}:$port"
        echo "If behind NAT or a provider firewall, allow TCP $port to the server IPv4 address."
        echo "Return to localhost: sudo bash install.sh --private"
    else
        close_firewall
        echo "Dashboard: http://127.0.0.1:$port"
        echo "SSH from your computer: ssh -N -L 127.0.0.1:18896:127.0.0.1:$port USER@SERVER"
        echo "Then browse to http://127.0.0.1:18896"
    fi
    echo "Logs: sudo journalctl -u $UNIT -f"
}

main "$@"
