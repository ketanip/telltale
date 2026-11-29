#!/usr/bin/env bash
# Install or upgrade Telltale on a fresh Linux server (EC2, any VPS) with systemd.
#
#   curl -fsSL https://ketanip.github.io/telltale/install.sh | sudo bash
#   curl -fsSL https://ketanip.github.io/telltale/install.sh | sudo bash -s -- --domain errors.example.com
#
# Options:
#   --domain <host>    serve https://<host> with an automatic Let's Encrypt certificate (ports 80 and 443 must be
#                      open and the DNS name must point at this server). Without it: http://<server-ip>:7419.
#   --email <address>  optional contact for Let's Encrypt expiry notices (with --domain).
#   --version <vX.Y.Z> install this release instead of the latest.
#
# What it does: downloads the release binary for this CPU, checks its SHA-256, installs it to
# /usr/local/bin/telltale, creates the `telltale` user, writes /etc/telltale/telltale.yml (only if it does not exist),
# installs the systemd unit, runs the database migrations and starts the service. Run it again to upgrade: the
# config and data are kept, the binary is replaced, migrations run, and the service restarts.
#
# Provided as is, with no warranty. Read it before you run it. Backups are OFF until you set backup.replica in
# /etc/telltale/telltale.yml.
set -euo pipefail

REPO="ketanip/telltale"
DOMAIN=""
EMAIL=""
VERSION=""

say() { printf '\033[1m==>\033[0m %s\n' "$*"; }
die() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --domain) DOMAIN="${2:-}"; shift 2 ;;
    --email) EMAIL="${2:-}"; shift 2 ;;
    --version) VERSION="${2:-}"; shift 2 ;;
    -h|--help) sed -n '2,20p' "$0" 2>/dev/null || true; exit 0 ;;
    *) die "unknown option: $1 (see --help)" ;;
  esac
done

[[ "$(uname -s)" == "Linux" ]] || die "this installer is for Linux servers"
[[ $EUID -eq 0 ]] || die "run as root (pipe to: sudo bash)"
command -v systemctl >/dev/null || die "systemd is required"
command -v curl >/dev/null || die "curl is required"
if command -v sha256sum >/dev/null; then SHA="sha256sum"; else die "sha256sum is required"; fi

case "$(uname -m)" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) die "unsupported CPU: $(uname -m) (amd64 and arm64 are built)" ;;
esac

if [[ -z "$VERSION" ]]; then
  # The latest release, from the redirect of /releases/latest (no API token needed).
  VERSION="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest" | sed 's|.*/tag/||')"
  [[ "$VERSION" == v* ]] || die "could not find the latest release"
fi
[[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || die "bad version: $VERSION"

BASE="https://github.com/$REPO/releases/download/$VERSION"
ASSET="telltale-$VERSION-linux-$ARCH"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

say "Downloading Telltale $VERSION for linux/$ARCH"
curl -fsSL -o "$TMP/$ASSET" "$BASE/$ASSET"
curl -fsSL -o "$TMP/sha256sums.txt" "$BASE/sha256sums.txt"
(cd "$TMP" && grep " $ASSET\$" sha256sums.txt | $SHA --check --status) || die "checksum mismatch for $ASSET"
curl -fsSL -o "$TMP/telltale.service" "https://raw.githubusercontent.com/$REPO/$VERSION/deploy/telltale.service"

UPGRADE=0
[[ -x /usr/local/bin/telltale ]] && UPGRADE=1

say "Installing the binary to /usr/local/bin/telltale"
if [[ $UPGRADE -eq 1 ]] && systemctl is-active --quiet telltale; then
  systemctl stop telltale
fi
install -m 0755 -o root -g root "$TMP/$ASSET" /usr/local/bin/telltale

if ! id telltale >/dev/null 2>&1; then
  say "Creating the telltale system user"
  useradd --system --home-dir /var/lib/telltale --shell /usr/sbin/nologin telltale
fi
install -d -m 0750 -o root -g telltale /etc/telltale
install -d -m 0700 -o telltale -g telltale /var/lib/telltale

CONFIG=/etc/telltale/telltale.yml
if [[ ! -f "$CONFIG" ]]; then
  if [[ -n "$DOMAIN" ]]; then
    URL="https://$DOMAIN"
    LISTEN=":443"
    TLS="auto"
  else
    # This server's address: the EC2 public IPv4 if available, else the first address of the host.
    TOKEN="$(curl -fsS -m 2 -X PUT http://169.254.169.254/latest/api/token \
      -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' 2>/dev/null || true)"
    IP=""
    [[ -n "$TOKEN" ]] && IP="$(curl -fsS -m 2 -H "X-aws-ec2-metadata-token: $TOKEN" \
      http://169.254.169.254/latest/meta-data/public-ipv4 2>/dev/null || true)"
    [[ -n "$IP" ]] || IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
    [[ -n "$IP" ]] || IP="localhost"
    URL="http://$IP:7419"
    LISTEN=":7419"
    TLS="off"
  fi
  say "Writing $CONFIG (url: $URL)"
  {
    echo "# Written by install.sh. All settings: telltale.example.yml in the repository."
    echo "url: $URL"
    echo "data_dir: /var/lib/telltale"
    echo "server:"
    echo "  listen: \"$LISTEN\""
    echo "  tls:"
    echo "    mode: \"$TLS\""
    [[ -n "$EMAIL" && "$TLS" == "auto" ]] && echo "    email: $EMAIL"
    echo "compliance:"
    echo "  mode: none"
    echo "# Backups are off. Set backup.replica (s3 or file) to turn them on; see Backups in the README."
  } > "$CONFIG"
  chown root:telltale "$CONFIG"
  chmod 0640 "$CONFIG"
else
  say "Keeping the existing $CONFIG"
fi

say "Installing the systemd unit"
install -m 0644 "$TMP/telltale.service" /etc/systemd/system/telltale.service
systemctl daemon-reload

say "Running database migrations"
runuser -u telltale -- /usr/local/bin/telltale migrate --config "$CONFIG"

say "Starting Telltale"
systemctl enable --now telltale >/dev/null
sleep 3
systemctl is-active --quiet telltale || { journalctl -u telltale -n 30 --no-pager; die "the service did not start"; }

URL_NOW="$(sed -n 's/^url: *//p' "$CONFIG" | head -1)"
echo
say "Telltale $VERSION is running at $URL_NOW"
if [[ $UPGRADE -eq 0 ]]; then
  PW_LINE="$(journalctl -u telltale --no-pager -o cat 2>/dev/null | grep -m1 'one-time password' || true)"
  if [[ -n "$PW_LINE" ]]; then
    echo "    First sign-in: $(echo "$PW_LINE" | sed -n 's/.*\(username [^ ]*\), one-time password \([^ ]*\).*/\1, password \2/p')"
    echo "    You will choose a new password at first sign-in. Lost it? sudo telltale admin reset-password --config $CONFIG"
  else
    echo "    The one-time admin password is in the log: sudo journalctl -u telltale | grep 'one-time password'"
  fi
  [[ "$URL_NOW" == http://*:7419 ]] && echo "    Open port 7419 in the firewall / security group, or use --domain for HTTPS."
fi
echo "    Status: systemctl status telltale    Logs: journalctl -u telltale -f    Check: sudo telltale doctor --config $CONFIG"
echo "    Backups are off until you set backup.replica in $CONFIG."
