#!/usr/bin/env bash
# Install Veyra Panel on a Debian/Ubuntu host.
#
#   sudo ./install-panel.sh --domain panel.example.com --email you@example.com
#
# Upgrades replace the binary; startup migrates the existing database schema.
set -euo pipefail

ROOT=${VEYRA_ROOT:-${SKYSBX_ROOT:-/opt/skysbx}}
DOMAIN=""
SUB_DOMAIN=""
EMAIL=""
SUB_DOMAIN_SET=0
EMAIL_SET=0
SRC_DIR=""
RELEASE=""
FROM_SOURCE=0
GH_TOKEN=${GITHUB_TOKEN:-}
GH_OWNER=${VEYRA_GH_OWNER:-${SKYSBX_GH_OWNER:-Zayvian}}
REF=${VEYRA_REF:-${SKYSBX_REF:-main}}

RED=$'\e[31m'; GRN=$'\e[32m'; YLW=$'\e[33m'; BLD=$'\e[1m'; RST=$'\e[0m'
say()  { printf '%s==>%s %s\n' "$BLD" "$RST" "$*"; }
ok()   { printf '%s  ok%s %s\n' "$GRN" "$RST" "$*"; }
warn() { printf '%s warn%s %s\n' "$YLW" "$RST" "$*"; }
die()  { printf '%s fail%s %s\n' "$RED" "$RST" "$*" >&2; exit 1; }

ACTION=install

usage() {
    cat <<EOF
Usage: sudo ./install-panel.sh [--domain <fqdn>] [options]

Run it with no install options in a terminal for the guided setup.

Actions (default: install)
  --version         What is installed.
  --upgrade         Rebuild from the current sources and restart. Reads the
                    domain back from the systemd unit, so it needs no
                    arguments. Existing data is kept; schema migrates at startup.
  --uninstall       Stop and remove the service and the binary. Keeps the
                    database, the certificates and the domain, so putting it
                    back is a no-argument --upgrade.
  --purge           --uninstall, and delete the database and certificates too.
                    That is every user, node and subscription — there is no
                    undo, and no copy anywhere else.

Install options
  --domain <fqdn>   Panel domain. Must already resolve to this server.
  --sub-domain <fqdn> Separate HTTPS subscription domain (optional).
  --email <addr>    Contact address for Let's Encrypt (recommended).
  --release <tag>   Install the prebuilt binary from this GitHub release. The
                    one-line installer passes the newest release itself.
  --from-source     Compile here (in Docker) instead of downloading a binary.
  --src <dir>       A checkout of the whole repository, to take the scripts
                    and, when compiling, the sources from.
  -h, --help        This text.

Ports 80 and 443 must be free: the panel terminates its own TLS and answers the
ACME challenge itself, so there is no reverse proxy to install or configure.
EOF
}

while [ $# -gt 0 ]; do
    case "$1" in
        --version)   ACTION=version; shift ;;
        --upgrade)   ACTION=upgrade; shift ;;
        --uninstall) ACTION=uninstall; shift ;;
        --purge)     ACTION=purge; shift ;;
        --domain)    DOMAIN=$2; shift 2 ;;
        --sub-domain) SUB_DOMAIN=$2; SUB_DOMAIN_SET=1; shift 2 ;;
        --email)     EMAIL=$2; EMAIL_SET=1; shift 2 ;;
        --src)       SRC_DIR=$2; shift 2 ;;
        --release)   RELEASE=$2; shift 2 ;;
        --from-source) FROM_SOURCE=1; shift ;;
        -h|--help)   usage; exit 0 ;;
        *) die "unknown option: $1 (try --help)" ;;
    esac
done

# ───────────────────────── version / uninstall / purge ─────────────────────

if [ "$ACTION" = version ]; then
    if [ -x "$ROOT/skysbx-panel" ]; then
        "$ROOT/skysbx-panel" -version
        printf 'installed  %s\n' "$(stat -c %y "$ROOT/skysbx-panel" 2>/dev/null | cut -d. -f1)"
        systemctl is-active --quiet skysbx-panel \
            && printf 'service    running\n' || printf 'service    not running\n'
        [ -f "$ROOT/skysbx.db" ] && printf 'database   %s (%s)\n' "$ROOT/skysbx.db" \
            "$(du -h "$ROOT/skysbx.db" 2>/dev/null | cut -f1)"
    else
        printf 'Veyra Panel is not installed at %s\n' "$ROOT"
    fi
    exit 0
fi

if [ "$ACTION" = uninstall ] || [ "$ACTION" = purge ]; then
    [ "$(id -u)" = 0 ] || die "run as root"

    say "removing the service"
    systemctl disable --now skysbx-panel >/dev/null 2>&1 || true
    rm -f /etc/systemd/system/skysbx-panel.service
    systemctl daemon-reload 2>/dev/null || true
    systemctl reset-failed 2>/dev/null || true
    ok "Veyra Panel stopped and removed"

    rm -f "$ROOT/skysbx-panel"
    # The build tree is scratch space, not data: a fresh clone on every run.
    rm -rf "$ROOT/build/skysbx-panel" "$ROOT/build/veyra-panel"
    ok "binary and build cache removed"

    # The same command manages either component. Keep it while a node remains
    # on this host; otherwise uninstalling Veyra should remove the shortcut too.
    if [ ! -f /etc/systemd/system/skysbx-node.service ] && [ ! -x "$ROOT/skysbx-node" ]; then
        rm -f /usr/local/bin/veyra
    fi

    if [ "$ACTION" = purge ]; then
        say "purging"
        # Every user, node and subscription lives in this one file. Nothing else
        # in this script destroys anything that cannot be rebuilt.
        rm -f "$ROOT/skysbx.db" "$ROOT/skysbx.db-wal" "$ROOT/skysbx.db-shm"
        rm -f "$ROOT/panel.env"
        rm -rf "$ROOT/certs"
        rm -rf "$ROOT/go-mod-cache" "$ROOT/go-build-cache"
        ok "database and certificates deleted"
        if command -v docker >/dev/null 2>&1; then
            docker image rm golang:1.27 >/dev/null 2>&1 \
                && ok "build image removed" || true
        fi
        if [ -f "$ROOT/.docker-installed-by-skysbx" ] && command -v docker >/dev/null 2>&1; then
            say "removing docker (this script installed it)"
            systemctl disable --now docker docker.socket containerd >/dev/null 2>&1 || true
            apt-get purge -y -qq docker-ce docker-ce-cli containerd.io \
                docker-buildx-plugin docker-compose-plugin >/dev/null 2>&1 || true
            apt-get autoremove -y -qq >/dev/null 2>&1 || true
            rm -rf /var/lib/docker /var/lib/containerd /etc/docker
            rm -f "$ROOT/.docker-installed-by-skysbx"
            ok "docker removed"
        fi
    fi

    # Shared with the node when both are on one host, so it goes only if this
    # was the last thing in it.
    rmdir "$ROOT/build" 2>/dev/null || true
    if rmdir "$ROOT" 2>/dev/null; then
        ok "$ROOT removed"
    else
        warn "$ROOT kept — it still holds files (the node's, or your own):"
        (ls -A "$ROOT" 2>/dev/null || true) | sed 's/^/       /'
    fi

    printf '\n%sVeyra Panel removed.%s\n' "$GRN" "$RST"
    [ "$ACTION" = uninstall ] && printf \
        'The database and certificates were kept at %s; --purge removes those too.\n' "$ROOT"
    exit 0
fi

if [ "$ACTION" = upgrade ]; then
    # panel.env first: it survives an --uninstall, so "reinstall" and "upgrade"
    # are the same command. The unit file is the fallback for panels installed
    # before panel.env existed.
    if [ -f "$ROOT/panel.env" ]; then
        DOMAIN=${DOMAIN:-$(sed -n 's/^SKYSBX_DOMAIN=//p' "$ROOT/panel.env")}
        SUB_DOMAIN=${SUB_DOMAIN:-$(sed -n 's/^SKYSBX_SUB_DOMAIN=//p' "$ROOT/panel.env")}
        EMAIL=${EMAIL:-$(sed -n 's/^SKYSBX_ACME_EMAIL=//p' "$ROOT/panel.env")}
    elif [ -f /etc/systemd/system/skysbx-panel.service ]; then
        DOMAIN=${DOMAIN:-$(sed -n 's/.*--domain \([^ ]*\).*/\1/p' \
            /etc/systemd/system/skysbx-panel.service | head -1)}
        EMAIL=${EMAIL:-$(sed -nE 's/.*--acme-email[= ]"?([^ "@]+@[^ "@]+)"?.*/\1/p' \
            /etc/systemd/system/skysbx-panel.service | head -1)}
    fi
    [ -n "$DOMAIN" ] || die "cannot tell which domain this panel serves; pass --domain"
    say "upgrading — domain $DOMAIN"
fi

# ─────────────────────────────── preflight ────────────────────────────────

say "preflight"
[ "$(id -u)" = 0 ] || die "run as root"

if [ -z "$DOMAIN" ]; then
    if [ -t 0 ]; then
        printf '  Panel domain (must already resolve here): '
        read -r DOMAIN
    fi
    [ -n "$DOMAIN" ] || { usage; die "--domain is required"; }
fi
# A separate HTTPS endpoint is optional, but it is the only setting that
# cannot be inferred from the main panel domain. Ask during a normal guided
# install, while allowing automation to make an explicit blank choice with
# --sub-domain "".
if [ "$ACTION" = install ] && [ "$SUB_DOMAIN_SET" = 0 ] && [ -t 0 ]; then
    printf '  Subscription domain [leave blank to use the panel domain]: '
    read -r SUB_DOMAIN
fi
if [ -n "$SUB_DOMAIN" ]; then
    SUB_DOMAIN=$(printf '%s' "$SUB_DOMAIN" | tr '[:upper:]' '[:lower:]')
    [[ "$SUB_DOMAIN" =~ ^[a-z0-9][a-z0-9.-]*\.[a-z0-9-]+$ ]] || die "--sub-domain must be a DNS hostname, without scheme or port"
    [ "$SUB_DOMAIN" != "$DOMAIN" ] || die "subscription domain must differ from panel domain"
fi
if [ -z "$EMAIL" ] && [ "$EMAIL_SET" = 0 ] && [ -t 0 ]; then
    printf "  Let's Encrypt contact email [skip]: "
    read -r EMAIL
fi
# Reject a saved/entered flag in place of an email before writing a broken unit.
if [ -n "$EMAIL" ]; then
    [[ "$EMAIL" =~ ^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+$ ]] \
        || die "invalid ACME email; pass --email with a valid address (check SKYSBX_ACME_EMAIL in $ROOT/panel.env)"
fi

# The administrator is set before the panel ever listens.
#
# Until one exists, /setup belongs to whoever reaches it first — and between
# the moment this script starts the service and the moment a human opens a
# browser, that is a race against everyone who can reach the domain. Asking
# here turns a window into no window.
#
# Only on a first install: an upgrade already has an administrator, and
# prompting for one would either be ignored or would silently replace it.
NEED_ADMIN=no
if [ "$ACTION" = install ] && [ ! -f "$ROOT/skysbx.db" ]; then
    NEED_ADMIN=yes
    ADMIN_USER=${SKYSBX_ADMIN_USER:-}
    ADMIN_PASS=${SKYSBX_ADMIN_PASSWORD:-}

    if [ -z "$ADMIN_PASS" ]; then
        # No terminal means no way to ask. Refusing beats carrying on: the
        # alternative is a panel whose administrator is whoever opens /setup
        # first, which is the thing this whole block exists to prevent.
        [ -t 0 ] || die "no terminal to ask for the administrator on.
  Set SKYSBX_ADMIN_USER and SKYSBX_ADMIN_PASSWORD, or run the script directly:
    git clone https://github.com/${GH_OWNER}/veyra-panel.git
    sudo ./veyra-panel/panel/deploy/install-panel.sh --domain $DOMAIN"

        printf '  Administrator username [admin]: '
        read -r ADMIN_USER || die "no administrator given"
        ADMIN_USER=${ADMIN_USER:-admin}

        # Never echoed, and never an argument to anything: an argument is in
        # the process list while it runs and in the shell's history after.
        # Bounded, so a terminal that keeps returning EOF cannot spin here.
        tries=0
        while :; do
            tries=$((tries + 1))
            [ "$tries" -le 5 ] || die "giving up on the administrator password"

            printf '  Administrator password (at least 12 characters): '
            stty -echo 2>/dev/null || true
            read -r ADMIN_PASS || { stty echo 2>/dev/null || true; die "no password given"; }
            stty echo 2>/dev/null || true
            printf '\n'
            if [ "${#ADMIN_PASS}" -lt 12 ]; then
                warn "too short — at least 12 characters"
                ADMIN_PASS=""
                continue
            fi

            printf '  Repeat it: '
            stty -echo 2>/dev/null || true
            read -r ADMIN_PASS2 || { stty echo 2>/dev/null || true; die "no password given"; }
            stty echo 2>/dev/null || true
            printf '\n'
            if [ "$ADMIN_PASS" != "$ADMIN_PASS2" ]; then
                warn "they do not match"
                ADMIN_PASS=""
                continue
            fi
            ADMIN_PASS2=""
            break
        done
    fi

    ADMIN_USER=${ADMIN_USER:-admin}
    [ "${#ADMIN_PASS}" -ge 12 ] || die "the administrator password must be at least 12 characters"
fi

command -v curl >/dev/null || { apt-get update -qq && apt-get install -y -qq curl; }
for p in git dig; do
    command -v "$p" >/dev/null || apt-get install -y -qq git dnsutils
done

PUBLIC_IP=$(curl -fsS --max-time 10 https://api.ipify.org || echo "")
RESOLVED=$( (dig +short "$DOMAIN" A @1.1.1.1 || true) | tail -1)
if [ -z "$RESOLVED" ]; then
    die "$DOMAIN has no A record"
elif [ -n "$PUBLIC_IP" ] && [ "$RESOLVED" != "$PUBLIC_IP" ]; then
    warn "$DOMAIN resolves to $RESOLVED but this host is $PUBLIC_IP"
    warn "the ACME HTTP-01 challenge needs a direct route, so turn off any proxy"
    if [ -t 0 ]; then
        printf '  continue anyway? [y/N] '
        read -r a; [ "$a" = y ] || [ "$a" = Y ] || exit 1
    fi
else
    ok "$DOMAIN -> $RESOLVED (this host)"
fi

# Only check the ports on a first install: on an upgrade they are held by the
# panel this script is about to replace.
if ! systemctl is-enabled --quiet skysbx-panel 2>/dev/null; then
    for port in 80 443; do
        if ss -tlnH | awk '{print $4}' | grep -qE "[:.]$port\$"; then
            die "port $port is in use; the panel terminates its own TLS and needs both"
        fi
    done
    ok "ports 80 and 443 are free"
fi

# ──────────────────────────────── build ───────────────────────────────────

install -d -m 0700 "$ROOT"
BUILD=$ROOT/build
mkdir -p "$BUILD"
# Keep Go's module and compilation caches outside the disposable build tree.
# Besides making a panel upgrade quicker, the same caches can be mounted by the
# same-host node installer so shared modules are downloaded only once.
GO_MOD_CACHE=$ROOT/go-mod-cache
GO_BUILD_CACHE=$ROOT/go-build-cache
install -d -m 0700 "$GO_MOD_CACHE" "$GO_BUILD_CACHE"

say "sources"
# Run from a checkout (the usual case: the launcher passes --src), the
# repository this script sits in is the source.
SELF_REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." 2>/dev/null && pwd || true)
if [ -z "$SRC_DIR" ] && [ -f "$SELF_REPO/panel/go.mod" ]; then
    SRC_DIR=$SELF_REPO
fi
if [ -n "$SRC_DIR" ]; then
    [ -f "$SRC_DIR/panel/go.mod" ] \
        || die "$SRC_DIR is not a checkout of the repository (no panel/go.mod)"
    rm -rf "$BUILD/veyra-panel"
    cp -a "$SRC_DIR" "$BUILD/veyra-panel"
    ok "using $SRC_DIR"
else
    URL="https://github.com/${GH_OWNER}/veyra-panel.git"
    rm -rf "$BUILD/veyra-panel"
    # The token goes in a per-command header, not in the URL: git writes the
    # remote URL into the clone's .git/config, and a token in it would sit on
    # disk for as long as the build directory does.
    if [ -n "$GH_TOKEN" ]; then
        git -c "http.extraHeader=Authorization: Basic $(printf 'x-access-token:%s' \
            "$GH_TOKEN" | base64 -w0)" \
            clone -q --branch "$REF" --depth 1 "$URL" "$BUILD/veyra-panel" \
            || die "cannot clone ${GH_OWNER}/veyra-panel (check GITHUB_TOKEN)"
    else
        git clone -q --branch "$REF" --depth 1 "$URL" "$BUILD/veyra-panel" \
            || die "cannot clone ${GH_OWNER}/veyra-panel (a private repo needs GITHUB_TOKEN)"
    fi
    ok "$(git -C "$BUILD/veyra-panel" rev-parse --short HEAD)"
fi

# Sources that travelled through a Windows checkout carry CRLF, and bash then
# fails on "bad interpreter".
find "$BUILD" -type f -name '*.sh' -exec sed -i 's/\r$//' {} + 2>/dev/null || true

# shellcheck source=../../deploy/release.sh
. "$BUILD/veyra-panel/deploy/release.sh"

# A prebuilt binary from the release when there is one: CI compiled it from
# the same commit these scripts came from. Compiling here is the fallback, or
# what --from-source asks for.
if [ "$FROM_SOURCE" = 0 ] && [ -n "$RELEASE" ] \
    && fetch_release_binary veyra-panel "$RELEASE" "$BUILD/veyra-panel/skysbx-panel"; then
    install -m 0755 "$BUILD/veyra-panel/skysbx-panel" "$ROOT/skysbx-panel"
    ok "panel binary installed ($RELEASE)"
else
    if [ "$FROM_SOURCE" = 0 ]; then
        warn "no prebuilt binary to download; compiling here instead"
    fi
    if ! command -v docker >/dev/null; then
        say "installing docker (used only to build; nothing runs in it)"
        curl -fsSL https://get.docker.com | sh >/dev/null
        # Remembered so --purge can remove Docker again without guessing. A host
        # that already had it is running something in it.
        touch "$ROOT/.docker-installed-by-skysbx"
    fi

    # Stamped into the binary so `--version` can answer what is running
    # without anyone reading a build log.
    # A release's own number (v1.0.3) when these sources are a release tag,
    # otherwise the commit.
    VER=$(git -C "$BUILD/veyra-panel" describe --tags --exact-match 2>/dev/null \
        || git -C "$BUILD/veyra-panel" rev-parse --short HEAD 2>/dev/null || echo unknown)

    say "building"
    docker run --rm -v "$BUILD/veyra-panel:/src" -w /src/panel \
        -v "$GO_MOD_CACHE:/go/pkg/mod" -v "$GO_BUILD_CACHE:/root/.cache/go-build" \
        -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 -e GOOS=linux \
        golang:1.27 \
        go build -trimpath -ldflags "-s -w -X main.version=$VER" -o /src/skysbx-panel ./cmd/panel
    install -m 0755 "$BUILD/veyra-panel/skysbx-panel" "$ROOT/skysbx-panel"
    ok "panel binary installed (built from source)"
fi

# Before the service starts, so there is never a moment where the panel is
# reachable without an administrator. The password goes in on stdin — printf is
# a shell builtin, so it never becomes a process with the password in its argv.
if [ "$NEED_ADMIN" = yes ]; then
    say "administrator"
    printf '%s' "$ADMIN_PASS" | "$ROOT/skysbx-panel" \
        -db "$ROOT/skysbx.db" -set-admin "$ADMIN_USER" >/dev/null \
        || die "could not set the administrator"
    ADMIN_PASS=""
    ok "administrator $ADMIN_USER is set"
fi

# ─────────────────────────────── service ──────────────────────────────────

say "service"
# Kept beside the data rather than only in the unit file, so that --upgrade
# still knows the domain after an --uninstall has removed the unit. Without it,
# reinstalling would mean remembering and retyping what the panel already knew.
cat > "$ROOT/panel.env" <<EOF
SKYSBX_DOMAIN=${DOMAIN}
SKYSBX_SUB_DOMAIN=${SUB_DOMAIN}
SKYSBX_ACME_EMAIL=${EMAIL}
EOF
chmod 600 "$ROOT/panel.env"

cat > /etc/systemd/system/skysbx-panel.service <<EOF
[Unit]
Description=Veyra Panel
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=${ROOT}
ExecStart=${ROOT}/skysbx-panel --domain ${DOMAIN} --sub-domain=${SUB_DOMAIN} --acme-email=${EMAIL} --db "${ROOT}/skysbx.db"
Restart=always
RestartSec=3

# Binding 80 and 443 is the only privilege it needs.
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ReadWritePaths=${ROOT}

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable -q skysbx-panel
systemctl restart skysbx-panel
ok "systemd unit installed"

install -m 0755 "$BUILD/veyra-panel/deploy/veyra-menu.sh" /usr/local/bin/veyra
ok "management command installed: veyra"

printf '    waiting for a certificate '
for _ in $(seq 1 60); do
    if curl -fsS --max-time 5 "https://$DOMAIN/login" >/dev/null 2>&1; then
        printf '\n'; ok "https://$DOMAIN is live"
        break
    fi
    printf '.'; sleep 3
done

if [ "$NEED_ADMIN" = yes ]; then
    LOGIN_LINE="Sign in  https://${DOMAIN}/login   as ${ADMIN_USER}"
    NEXT_LINE="Next: sign in, then add a node and copy its join token."
else
    LOGIN_LINE="Sign in  https://${DOMAIN}/login"
    NEXT_LINE="Next: sign in. Forgot the password? ${ROOT}/skysbx-panel -db ${ROOT}/skysbx.db -set-admin <user>; lost the 2FA phone? same with -reset-2fa"
fi

cat <<EOF

${GRN}Veyra Panel
===========
Panel     https://${DOMAIN}
${LOGIN_LINE}
Data      ${ROOT}/skysbx.db          ← the whole of the panel's state

Logs      journalctl -u skysbx-panel -f

${NEXT_LINE}${RST}
EOF
