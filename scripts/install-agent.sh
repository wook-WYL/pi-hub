#!/bin/sh
# Pi-Hub pi-agent one-shot installer for Raspberry Pi OS / Debian-like
# systems with NetworkManager + systemd.
#
# Usage:
#   sudo ./install-agent.sh [--binary PATH] [--token TOKEN] [--port 18080]
#
# If --binary is omitted, the script looks for a pi-agent binary next
# to itself (pi-agent-linux-arm64 / -armv7 / -amd64, or plain
# pi-agent), matching this machine's architecture.
#
# The script is idempotent: re-running upgrades the binary and
# restarts the service. Uninstall:
#   sudo systemctl disable --now pi-agent
#   sudo rm /etc/systemd/system/pi-agent.service /usr/local/bin/pi-agent
#   sudo systemctl daemon-reload
set -eu

BINARY=""
TOKEN="${PI_HUB_TOKEN:-${PIHUB_TOKEN:-}}"
PORT="18080"
INSTALL_PATH="/usr/local/bin/pi-agent"
UNIT_PATH="/etc/systemd/system/pi-agent.service"
ENV_PATH="/etc/pi-hub-agent.env"

while [ $# -gt 0 ]; do
  case "$1" in
    --binary) BINARY="$2"; shift 2 ;;
    --token) TOKEN="$2"; shift 2 ;;
    --port) PORT="$2"; shift 2 ;;
    -h|--help)
      sed -n '2,20p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

if [ "$(id -u)" -ne 0 ]; then
  echo "ERROR: please run with sudo (installing to $INSTALL_PATH and systemd)." >&2
  exit 1
fi

# --- pick binary by architecture ---
if [ -z "$BINARY" ]; then
  case "$(uname -m)" in
    aarch64|arm64) ARCH="arm64" ;;
    armv7l|armv6l) ARCH="armv7" ;;
    x86_64|amd64) ARCH="amd64" ;;
    *) echo "ERROR: unsupported architecture $(uname -m); pass --binary explicitly." >&2; exit 1 ;;
  esac
  SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
  for candidate in \
    "$SCRIPT_DIR/pi-agent-linux-$ARCH" \
    "$SCRIPT_DIR/dist/pi-agent-linux-$ARCH" \
    "$SCRIPT_DIR/../dist/pi-agent-linux-$ARCH" \
    "$SCRIPT_DIR/pi-agent" \
    "./pi-agent-linux-$ARCH" \
    "./pi-agent"; do
    if [ -f "$candidate" ]; then BINARY="$candidate"; break; fi
  done
  if [ -z "$BINARY" ]; then
    echo "ERROR: no pi-agent binary found for arch $ARCH next to this script." >&2
    echo "Download/build one (see README) or pass --binary PATH." >&2
    exit 1
  fi
fi
if [ ! -f "$BINARY" ]; then
  echo "ERROR: binary not found: $BINARY" >&2
  exit 1
fi

# --- sanity checks (warnings, not fatal) ---
if ! command -v nmcli >/dev/null 2>&1; then
  echo "WARNING: nmcli not found. Wi-Fi provisioning needs NetworkManager:" >&2
  echo "         sudo apt install network-manager" >&2
  echo "         (Raspberry Pi OS Bookworm/Trixie ships it by default.)" >&2
fi
if ! command -v systemctl >/dev/null 2>&1; then
  echo "ERROR: systemd (systemctl) not found; install the binary manually:" >&2
  echo "       sudo install -m 0755 \"$BINARY\" $INSTALL_PATH && $INSTALL_PATH" >&2
  exit 1
fi

echo "Installing $BINARY -> $INSTALL_PATH"
install -m 0755 "$BINARY" "$INSTALL_PATH"

# Token lives in a root-only env file, never in the unit or argv.
if [ -n "$TOKEN" ]; then
  umask 077
  printf 'PI_HUB_TOKEN=%s\n' "$TOKEN" > "$ENV_PATH"
  chmod 600 "$ENV_PATH"
  echo "Agent token written to $ENV_PATH (mode 600). token_required=true"
else
  rm -f "$ENV_PATH"
  echo "No token set: agent API is unauthenticated on the local network."
  echo "Re-run with --token <secret> to require Authorization: Bearer <token>."
fi

cat > "$UNIT_PATH" <<EOF
[Unit]
Description=Pi-Hub agent (discovery heartbeat + Wi-Fi provisioning)
After=network.target NetworkManager.service
Wants=NetworkManager.service

[Service]
Type=simple
EnvironmentFile=-$ENV_PATH
ExecStart=$INSTALL_PATH --listen :$PORT
Restart=on-failure
RestartSec=3
# Runs as root: nmcli needs to modify system connections.
User=root

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable pi-agent >/dev/null
systemctl restart pi-agent
sleep 1
if systemctl is-active --quiet pi-agent; then
  echo "pi-agent is running on port $PORT and broadcasting heartbeats (UDP 45678)."
  echo "Status:  systemctl status pi-agent"
  echo "Logs:    journalctl -u pi-agent -f"
else
  echo "ERROR: pi-agent failed to start. Check: journalctl -u pi-agent -n 50" >&2
  exit 1
fi
