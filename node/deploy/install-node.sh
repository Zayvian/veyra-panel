#!/usr/bin/env bash
# Install a Veyra Node on a Debian/Ubuntu host and point it at a panel.
#
#   sudo ./install-node.sh --panel https://panel.example.com --token <token>
#
# Re-running upgrades the binary in place.
set -euo pipefail

ROOT=${VEYRA_ROOT:-${SKYSBX_ROOT:-/opt/skysbx}}
PANEL=""
TOKEN=""
DOMAIN=""
EMAIL=""
CF_TOKEN=""
SKIP_CERT=0
SRC_DIR=""
FORK_DIR=""
RELEASE=""
FROM_SOURCE=0
GH_TOKEN=${GITHUB_TOKEN:-}
GH_OWNER=${VEYRA_GH_OWNER:-${SKYSBX_GH_OWNER:-Zayvian}}
# Kept for compatibility with the original one-line installer. When set, this
# is a full Git URL for the patched core; otherwise it follows GH_OWNER.
CORE_REPO=${VEYRA_CORE_REPO:-${SKYSBX_FORK:-veyra-core}}
REF=${VEYRA_REF:-${SKYSBX_REF:-main}}

RED=$'\e[31m'; GRN=$'\e[32m'; YLW=$'\e[33m'; BLD=$'\e[1m'; RST=$'\e[0m'
say()  { printf '%s==>%s %s\n' "$BLD" "$RST" "$*"; }
ok()   { printf '%s  ok%s %s\n' "$GRN" "$RST" "$*"; }
warn() { printf '%s warn%s %s\n' "$YLW" "$RST" "$*"; }
die()  { printf '%s fail%s %s\n' "$RED" "$RST" "$*" >&2; exit 1; }

ACTION=install

usage() {
    cat <<EOF
Usage: sudo ./install-node.sh [--panel <url> --token <token>] [options]

Run it with no install options in a terminal for the guided setup.

Actions (default: install)
  --version         What is installed, including the sing-box it embeds and
                    the Xray beside it.
  --upgrade         Install the current release and restart. Reads the panel
                    URL and token back from ${ROOT}/node.env, so it needs no
                    arguments. This is also how the sing-box core is updated:
                    the node links it, so a new binary is the upgrade. Xray
                    is brought to the version in node/xray.lock too.
  --uninstall       Stop and remove the service and the binary. Keeps the
                    certificate and ${ROOT}/node.env, so a reinstall is a
                    no-argument --upgrade away.
  --purge           --uninstall, and delete everything else this installer
                    created: the environment file, the certificate, the build
                    cache, the Let's Encrypt account for this node's domain,
                    the BBR sysctl file, and Docker if this script was the
                    one that installed it.

Install options
  --panel <url>     Panel base URL, e.g. https://panel.example.com
  --token <token>   Join token, shown once when the node was added in the panel.

  --domain <fqdn>   This node's own domain. AnyTLS, Hysteria2 and TUIC need a
                    certificate; Reality and Shadowsocks do not. Use DNS-only
                    records: these proxy endpoints cannot use an HTTP CDN.
  --email <addr>    Let's Encrypt contact address (default admin@<domain>).
  --cf-token <tok>  Cloudflare API token, to validate over DNS-01 when port 80
                    is not reachable.
  --no-cert         Skip certificate issuance.

  --release <tag>   Install the prebuilt binary from this GitHub release. The
                    one-line installer passes the newest release itself.
  --from-source     Compile here (in Docker) instead of downloading a binary.
                    Slow on a small machine: it builds all of sing-box.
  --src <dir>       A checkout of the whole repository, to take the scripts
                    and, when compiling, the sources from.
  --fork <dir>      When compiling, use this sing-box checkout instead of the
                    veyra-core commit named in node/core.lock.
  -h, --help        This text.
EOF
}

while [ $# -gt 0 ]; do
    case "$1" in
        --version)   ACTION=version; shift ;;
        --upgrade)   ACTION=upgrade; shift ;;
        --uninstall) ACTION=uninstall; shift ;;
        --purge)     ACTION=purge; shift ;;
        --panel)     PANEL=$2; shift 2 ;;
        --token)     TOKEN=$2; shift 2 ;;
        --domain)    DOMAIN=$2; shift 2 ;;
        --email)     EMAIL=$2; shift 2 ;;
        --cf-token)  CF_TOKEN=$2; shift 2 ;;
        --no-cert)   SKIP_CERT=1; shift ;;
        --src)       SRC_DIR=$2; shift 2 ;;
        --fork)      FORK_DIR=$2; shift 2 ;;
        --release)   RELEASE=$2; shift 2 ;;
        --from-source) FROM_SOURCE=1; shift ;;
        -h|--help)   usage; exit 0 ;;
        *) die "unknown option: $1 (try --help)" ;;
    esac
done

# ───────────────────────── version / uninstall / purge ─────────────────────

if [ "$ACTION" = version ]; then
    if [ -x "$ROOT/skysbx-node" ]; then
        "$ROOT/skysbx-node" -version
        printf 'installed  %s\n' "$(stat -c %y "$ROOT/skysbx-node" 2>/dev/null | cut -d. -f1)"
        systemctl is-active --quiet skysbx-node \
            && printf 'service    running\n' || printf 'service    not running\n'
    else
        printf 'Veyra Node is not installed at %s\n' "$ROOT"
    fi
    exit 0
fi

if [ "$ACTION" = uninstall ] || [ "$ACTION" = purge ]; then
    [ "$(id -u)" = 0 ] || die "run as root"

    say "removing the service"
    systemctl disable --now skysbx-node >/dev/null 2>&1 || true
    rm -f /etc/systemd/system/skysbx-node.service
    systemctl daemon-reload 2>/dev/null || true
    systemctl reset-failed 2>/dev/null || true
    ok "Veyra Node stopped and removed"

    rm -f "$ROOT/skysbx-node" "$ROOT/xray"
    # The build tree is this installer's scratch space, not data: it is a fresh
    # clone on every run.
    rm -rf "$ROOT/build/skysbx-node" "$ROOT/build/skysbx-core" \
        "$ROOT/build/veyra-node" "$ROOT/build/veyra-core"
    ok "binary and build cache removed"

    # Keep the shared command if the panel is still installed on this host.
    if [ ! -f /etc/systemd/system/skysbx-panel.service ] && [ ! -x "$ROOT/skysbx-panel" ]; then
        rm -f /usr/local/bin/veyra
    fi

    if [ "$ACTION" = purge ]; then
        say "purging"
        # Read the domain back before deleting the hook that names it.
        #
        # Guarded, because there may be no hook: with pipefail a failing sed
        # makes the whole pipeline fail, a failing pipeline makes the
        # assignment fail, and set -e then ends the script — silently, halfway
        # through a purge, having removed the service but nothing else.
        PURGE_DOMAIN=""
        if [ -f "$ROOT/certbot-deploy.sh" ]; then
            PURGE_DOMAIN=$( (sed -n 's|^LIVE=/etc/letsencrypt/live/||p' \
                "$ROOT/certbot-deploy.sh" || true) | head -1)
        fi
        rm -f "$ROOT/node.env" "$ROOT/cert.pem" "$ROOT/key.pem" "$ROOT/certbot-deploy.sh"
        # The running kernel keeps BBR until the next boot; only the file goes.
        rm -f /etc/sysctl.d/99-veyra-bbr.conf
        if [ -n "$PURGE_DOMAIN" ] && command -v certbot >/dev/null 2>&1; then
            certbot delete --cert-name "$PURGE_DOMAIN" --non-interactive >/dev/null 2>&1 \
                && ok "certificate for $PURGE_DOMAIN deleted" || true
        fi
        # Only what this script pulled, and only if nothing is using it.
        if command -v docker >/dev/null 2>&1; then
            docker image rm golang:1.26.5 >/dev/null 2>&1 \
                && ok "build image removed" || true
        fi
        # Docker goes only if this script was the one that installed it. A host
        # that already ran Docker is running something in it.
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

    # Shared with the panel when both are on one host, so it goes only if this
    # was the last thing in it.
    rmdir "$ROOT/build" 2>/dev/null || true
    if rmdir "$ROOT" 2>/dev/null; then
        ok "$ROOT removed"
    else
        warn "$ROOT kept — it still holds files (the panel's, or your own):"
        (ls -A "$ROOT" 2>/dev/null || true) | sed 's/^/       /'
    fi

    printf '\n%sVeyra Node removed.%s\n' "$GRN" "$RST"
    [ "$ACTION" = uninstall ] && printf \
        'The certificate and %s/node.env were kept; --purge removes those too.\n' "$ROOT"
    exit 0
fi

if [ "$ACTION" = upgrade ]; then
    [ -f "$ROOT/node.env" ] || die "nothing installed at $ROOT (run without --upgrade first)"
    # shellcheck disable=SC1090
    PANEL=${PANEL:-$(sed -n 's/^SKYSBX_PANEL=//p' "$ROOT/node.env")}
    TOKEN=${TOKEN:-$(sed -n 's/^SKYSBX_TOKEN=//p' "$ROOT/node.env")}
    [ -n "$PANEL" ] && [ -n "$TOKEN" ] || die "cannot read the panel URL and token from $ROOT/node.env"
    # certbot renews on its own timer; an upgrade has no business reissuing.
    SKIP_CERT=1
    say "upgrading — panel $PANEL"
fi

ask() { # ask <var> <prompt>
    local __var=$1 __prompt=$2 __reply=""
    [ -n "${!__var}" ] && return 0
    [ -t 0 ] || die "$__prompt is required (no terminal to ask on)"
    printf '  %s: ' "$__prompt"
    read -r __reply
    printf -v "$__var" '%s' "$__reply"
    [ -n "${!__var}" ] || die "$__prompt is required"
}

ask_secret() { # ask_secret <var> <prompt>
    local __var=$1 __prompt=$2 __reply=""
    [ -n "${!__var}" ] && return 0
    [ -t 0 ] || die "$__prompt is required (no terminal to ask on)"
    printf '  %s: ' "$__prompt"
    stty -echo
    if ! read -r __reply; then
        stty echo
        printf '\n'
        die "$__prompt is required"
    fi
    stty echo
    printf '\n'
    printf -v "$__var" '%s' "$__reply"
    [ -n "${!__var}" ] || die "$__prompt is required"
}

# An upgrade already knows all of this: it read the panel URL and token out of
# node.env, and the certificate is certbot's business, not this run's.
if [ "$ACTION" != upgrade ]; then
    say "node configuration"
    ask PANEL "Panel URL (https://panel.example.com)"
    ask_secret TOKEN "Join token (input hidden)"
    if [ -z "$DOMAIN" ] && [ -t 0 ]; then
        printf "  Node domain (required for AnyTLS/Hysteria2/TUIC; otherwise blank): "
        read -r DOMAIN
    fi
    if [ -n "$DOMAIN" ] && [ -z "$EMAIL" ]; then
        DEFAULT_EMAIL="admin@$DOMAIN"
        if [ -t 0 ]; then
            printf "  Let's Encrypt contact email [%s]: " "$DEFAULT_EMAIL"
            read -r EMAIL
        fi
        EMAIL=${EMAIL:-$DEFAULT_EMAIL}
    fi
fi

# ─────────────────────────────── preflight ────────────────────────────────

say "preflight"
[ "$(id -u)" = 0 ] || die "run as root"

command -v nft >/dev/null || { apt-get update -qq && apt-get install -y -qq nftables; }
command -v curl >/dev/null || { apt-get update -qq && apt-get install -y -qq curl; }
for p in git dig; do
    command -v "$p" >/dev/null || apt-get install -y -qq git dnsutils
done

if [ -n "$DOMAIN" ]; then
    PUBLIC_IP=$(curl -fsS --max-time 10 https://api.ipify.org || echo "")
    RESOLVED=$( (dig +short "$DOMAIN" A @1.1.1.1 || true) | tail -1)
    if [ -z "$RESOLVED" ]; then
        warn "$DOMAIN has no A record; check DNS before using AnyTLS/Hysteria2/TUIC"
    elif [ -n "$PUBLIC_IP" ] && [ "$RESOLVED" != "$PUBLIC_IP" ]; then
        warn "$DOMAIN resolves to $RESOLVED but this host is $PUBLIC_IP"
        warn "if the record is proxied, switch it to DNS only: these proxy"
        warn "protocols cannot use an HTTP CDN"
    else
        ok "$DOMAIN -> $RESOLVED (this host)"
    fi
fi

# The panel has to be reachable before anything is built.
STATUS=$(curl -s -o /dev/null -w '%{http_code}' --max-time 15 "${PANEL%/}/login" || echo 000)
[ "$STATUS" = 000 ] && die "cannot reach $PANEL"
ok "panel reachable"

# ───────────────────────────────── bbr ────────────────────────────────────

# BBR with the fq qdisc holds throughput on lossy cross-border routes where the
# default cubic halves its rate at every lost packet. It only affects TCP
# (Reality, Trojan, AnyTLS, ...); Hysteria2 and TUIC bring their own
# congestion control. Turning it on is worth a warning when it cannot be done
# (a container shares the host's kernel, an old kernel has no BBR), never a
# failed install. An upgrade runs this too, so older nodes pick it up.
BBR_CONF=${BBR_CONF:-/etc/sysctl.d/99-veyra-bbr.conf}
PROC_SYS=${PROC_SYS:-/proc/sys}
SYSCTL_MAIN=${SYSCTL_MAIN:-/etc/sysctl.conf}
bbr_persist() {
    mkdir -p "$(dirname "$BBR_CONF")"
    printf '%s\n' '# Written by the Veyra Node installer.' \
        'net.core.default_qdisc=fq' 'net.ipv4.tcp_congestion_control=bbr' > "$BBR_CONF"
}
enable_bbr() {
    local cc qdisc virt kver major minor
    cc=$(cat "$PROC_SYS/net/ipv4/tcp_congestion_control" 2>/dev/null || true)
    qdisc=$(cat "$PROC_SYS/net/core/default_qdisc" 2>/dev/null || true)

    # OpenVZ, LXC, podman and the like run on the host's kernel and may not
    # change its network settings; the host decides.
    virt=$(systemd-detect-virt --container 2>/dev/null || true)
    if [ -z "$virt" ] && [ -d /proc/vz ] && [ ! -d /proc/bc ]; then virt=openvz; fi
    if [ "$virt" = none ]; then virt=""; fi

    if [ "$cc" = bbr ] && [ "$qdisc" = fq ]; then
        # Already on, by hand or by an earlier run. Written down only if no
        # sysctl file says so yet, so a reboot does not quietly undo it.
        if [ -z "$virt" ] && ! grep -Eqs '^[[:space:]]*net\.ipv4\.tcp_congestion_control[[:space:]]*=[[:space:]]*bbr' \
            "$SYSCTL_MAIN" "$(dirname "$BBR_CONF")"/*.conf; then
            bbr_persist || { warn "could not write $BBR_CONF; BBR is on until the next boot"; return 0; }
            ok "BBR already enabled; persisted in $BBR_CONF"
        else
            ok "BBR already enabled"
        fi
        return 0
    fi

    if [ -n "$virt" ]; then
        warn "this host is a container ($virt); BBR is the host kernel's setting (current: ${cc:-unknown})"
        return 0
    fi

    kver=$(uname -r 2>/dev/null || true)
    major=$(printf '%s' "$kver" | cut -d. -f1)
    minor=$(printf '%s' "$kver" | cut -d. -f2 | tr -cd '0-9')
    case "$major" in ''|*[!0-9]*) major=0 ;; esac
    minor=${minor:-0}
    if [ "$major" -lt 4 ] || { [ "$major" -eq 4 ] && [ "$minor" -lt 9 ]; }; then
        warn "kernel $kver is older than 4.9 and has no BBR; keeping ${cc:-the default}"
        return 0
    fi

    modprobe tcp_bbr >/dev/null 2>&1 || true
    if ! grep -qw bbr "$PROC_SYS/net/ipv4/tcp_available_congestion_control" 2>/dev/null; then
        warn "this kernel offers no BBR (tcp_bbr module missing); keeping ${cc:-the default}"
        return 0
    fi

    # Applied first and written down only once it took, so a host where it
    # cannot be set is not left with a file that fails at every boot.
    if ! sysctl -q -w net.core.default_qdisc=fq >/dev/null 2>&1 \
        || ! sysctl -q -w net.ipv4.tcp_congestion_control=bbr >/dev/null 2>&1; then
        warn "could not enable BBR (sysctl refused); keeping ${cc:-the default}"
        return 0
    fi
    # Its own file rather than a line appended to /etc/sysctl.conf, so a
    # re-run rewrites it instead of adding duplicates, and --purge can remove
    # it. 99- sorts after Debian's 99-sysctl.conf, so it is applied last.
    bbr_persist || { warn "could not write $BBR_CONF; BBR is on until the next boot"; return 0; }
    ok "BBR enabled (was ${cc:-unknown}); persisted in $BBR_CONF"
}
say "tcp congestion control"
enable_bbr || warn "could not enable BBR; the node works without it"

# ──────────────────────────────── build ───────────────────────────────────

install -d -m 0700 "$ROOT"
BUILD=$ROOT/build
mkdir -p "$BUILD"

fetch() { # fetch <repo-name-or-url> <dest> [ref]
    local repo=$1 dest=$2 ref=${3:-$REF} url label
    case "$repo" in
        http://*|https://*|ssh://*|git@*)
            url=$repo
            label=${repo##*/}
            label=${label%.git}
            ;;
        *)
            url="https://github.com/${GH_OWNER}/${repo}.git"
            label=$repo
            ;;
    esac
    rm -rf "$dest"
    # The token goes in a per-command header, not in the URL: git writes the
    # remote URL into the clone's .git/config, and a token in it would sit on
    # disk for as long as the build directory does.
    if [ -n "$GH_TOKEN" ]; then
        git -c "http.extraHeader=Authorization: Basic $(printf 'x-access-token:%s' \
            "$GH_TOKEN" | base64 -w0)" \
            clone -q --branch "$ref" --depth 1 "$url" "$dest" \
            || die "cannot clone ${GH_OWNER}/${repo} (check GITHUB_TOKEN)"
    else
        git clone -q --branch "$ref" --depth 1 "$url" "$dest" \
            || die "cannot clone ${GH_OWNER}/${repo} (a private repo needs GITHUB_TOKEN)"
    fi
    ok "${label}@$(git -C "$dest" rev-parse --short HEAD)"
}

say "sources"
# The repository holds both the panel and the node; $BUILD/veyra-node is a copy
# of all of it, and the node's own sources are in its node/ directory.
#
# Run from a checkout (the usual case: the launcher passes --src), the
# repository this script sits in is the source.
SELF_REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." 2>/dev/null && pwd || true)
if [ -z "$SRC_DIR" ] && [ -f "$SELF_REPO/node/go.mod" ]; then
    SRC_DIR=$SELF_REPO
fi
if [ -n "$SRC_DIR" ]; then
    [ -f "$SRC_DIR/node/go.mod" ] \
        || die "$SRC_DIR is not a checkout of the repository (no node/go.mod)"
    rm -rf "$BUILD/veyra-node"; cp -a "$SRC_DIR" "$BUILD/veyra-node"; ok "using $SRC_DIR"
else
    fetch veyra-panel "$BUILD/veyra-node"
fi

find "$BUILD" -type f -name '*.sh' -exec sed -i 's/\r$//' {} + 2>/dev/null || true

# shellcheck source=../../deploy/release.sh
. "$BUILD/veyra-node/deploy/release.sh"

# A prebuilt binary from the release when there is one: CI compiled it from
# the same commit these scripts came from, against the core in core.lock.
# Compiling here is the fallback, or what --from-source asks for — and on a
# small machine it is the part that takes the better part of an hour.
if [ "$FROM_SOURCE" = 0 ] && [ -n "$RELEASE" ] && [ -z "$FORK_DIR" ] \
    && fetch_release_binary veyra-node "$RELEASE" "$BUILD/veyra-node/skysbx-node"; then
    install -m 0755 "$BUILD/veyra-node/skysbx-node" "$ROOT/skysbx-node"
    ok "node binary installed ($RELEASE)"
else
    if [ "$FROM_SOURCE" = 0 ] && [ -z "$FORK_DIR" ]; then
        warn "no prebuilt binary to download; compiling here instead"
    fi

    # The core is pinned: node/go.mod replaces sing-box with ../../veyra-core,
    # and node/core.lock says which commit that has to be.
    LOCK=$BUILD/veyra-node/node/core.lock
    CORE_REF=$(sed -n 's/^CORE_REF=//p' "$LOCK")
    CORE_COMMIT=$(sed -n 's/^CORE_COMMIT=//p' "$LOCK")
    [ -n "$CORE_REF" ] && [ -n "$CORE_COMMIT" ] || die "cannot read $LOCK"
    if [ -n "$FORK_DIR" ]; then
        rm -rf "$BUILD/veyra-core"; cp -a "$FORK_DIR" "$BUILD/veyra-core"
        warn "using $FORK_DIR instead of veyra-core $CORE_REF"
    else
        fetch "$CORE_REPO" "$BUILD/veyra-core" "$CORE_REF"
        [ "$(git -C "$BUILD/veyra-core" rev-parse HEAD)" = "$CORE_COMMIT" ] \
            || die "veyra-core $CORE_REF is not commit $CORE_COMMIT named in core.lock; refusing to build"
    fi

    if ! command -v docker >/dev/null; then
        say "installing docker (used only to build; nothing runs in it)"
        curl -fsSL https://get.docker.com | sh >/dev/null
        # Remembered so --purge can remove Docker again without guessing. A
        # host that already had it is running something in it.
        touch "$ROOT/.docker-installed-by-skysbx"
    fi

    # Stamped into the binary so `--version` can answer what is running
    # without anyone reading a build log.
    # A release's own number (v1.0.3) when these sources are a release tag,
    # otherwise the commit.
    VER=$(git -C "$BUILD/veyra-node" describe --tags --exact-match 2>/dev/null \
        || git -C "$BUILD/veyra-node" rev-parse --short HEAD 2>/dev/null || echo unknown)
    CORE_VER=$(printf '%s' "$CORE_REF" | sed 's/^v//; s/-veyra.*//')

    say "building"
    # The build tags are not optional: without them the binary compiles but
    # exits at startup on "clash api is not included in this build". Go must
    # be 1.26.x — 1.27 fails to link, because sing-box reaches an unexported
    # http2 field through go:linkname.
    docker run --rm -v "$BUILD:/src" -w /src/veyra-node/node \
        -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 -e GOOS=linux \
        golang:1.26.5 \
        go build -trimpath \
            -tags 'with_clash_api,with_v2ray_api,with_utls,with_acme,with_quic' \
            -ldflags "-s -w -X main.version=$VER \
                      -X github.com/sagernet/sing-box/constant.Version=$CORE_VER" \
            -o /src/veyra-node/skysbx-node ./cmd/node
    install -m 0755 "$BUILD/veyra-node/skysbx-node" "$ROOT/skysbx-node"
    ok "node binary installed (built from source)"
fi

# ───────────────────────────────── xray ───────────────────────────────────

# Xray serves the inbounds the panel assigns to it, as a separate program the
# node starts beside itself: it looks for ${ROOT}/xray. Without it the node
# serves its sing-box inbounds as before and tells the panel it has no Xray,
# so getting Xray is worth a warning, never a failed install.
XRAY_LOCK=$BUILD/veyra-node/node/xray.lock
XRAY_VERSION=$(sed -n 's/^XRAY_VERSION=//p' "$XRAY_LOCK" 2>/dev/null || true)
xray_is_current() {
    local v
    [ -x "$ROOT/xray" ] || return 1
    # Not piped into head: under pipefail a writer cut off early fails the test.
    v=$("$ROOT/xray" version 2>/dev/null) || return 1
    case "$v" in "Xray $XRAY_VERSION "*) return 0 ;; *) return 1 ;; esac
}
if [ -z "$XRAY_VERSION" ]; then
    warn "no node/xray.lock in these sources; skipping Xray"
elif xray_is_current; then
    ok "xray $XRAY_VERSION already installed"
elif [ "$FROM_SOURCE" = 0 ] && [ -n "$RELEASE" ] \
    && fetch_release_binary veyra-xray "$RELEASE" "$BUILD/xray" \
    && install -m 0755 "$BUILD/xray" "$ROOT/xray" && xray_is_current; then
    ok "xray $XRAY_VERSION installed ($RELEASE)"
elif command -v docker >/dev/null; then
    # Only when Docker is already here: installing it just for Xray would
    # turn a missing extra into the slow part of the install.
    say "building xray $XRAY_VERSION"
    if docker run --rm -v "$BUILD:/src" -w /src/veyra-node/node \
        -e GOFLAGS=-buildvcs=false golang:1.26.5 \
        sh deploy/build-xray.sh /src/xray \
        && install -m 0755 "$BUILD/xray" "$ROOT/xray" && xray_is_current; then
        ok "xray $XRAY_VERSION installed (built from source)"
    else
        warn "could not build xray; Xray inbounds will not run on this node"
    fi
else
    warn "no xray to download and no Docker to build it; Xray inbounds will not run on this node"
fi
rm -f "$BUILD/xray"

# ────────────────────────────── certificate ───────────────────────────────

# AnyTLS, Hysteria2 and TUIC need a certificate. Reality uses its own key pair;
# Shadowsocks 2022 has no TLS layer.
if [ -n "$DOMAIN" ] && [ "$SKIP_CERT" = 0 ]; then
    # A panel and node may share this host and domain.  The panel's CertMagic
    # listener already owns :80, so certbot --standalone cannot work here.
    # Reuse the panel certificate just as the combined installer does.  This
    # also makes the ordinary node installer safe to use after a panel was
    # installed first.
    PANEL_DOMAIN=""
    if [ -f "$ROOT/panel.env" ]; then
        PANEL_DOMAIN=$(sed -n 's/^SKYSBX_DOMAIN=//p' "$ROOT/panel.env" | head -1)
    fi
    if [ "$PANEL_DOMAIN" = "$DOMAIN" ]; then
        PANEL_CERT=$(find "$ROOT/certs/certificates" -type f -name "$DOMAIN.crt" -print -quit 2>/dev/null || true)
        PANEL_KEY=${PANEL_CERT%.crt}.key
        if [ -n "$PANEL_CERT" ] && [ -f "$PANEL_KEY" ]; then
            ln -sfn "$PANEL_CERT" "$ROOT/cert.pem"
            ln -sfn "$PANEL_KEY" "$ROOT/key.pem"
            ok "reusing the local panel certificate"
            SKIP_CERT=1
        else
            warn "local panel domain matches, but its certificate was not found under $ROOT/certs"
        fi
    fi
fi

if [ -n "$DOMAIN" ] && [ "$SKIP_CERT" = 0 ]; then
    say "certificate for $DOMAIN"
    command -v certbot >/dev/null || apt-get install -y -qq certbot

    cat > "$ROOT/certbot-deploy.sh" <<EOF
#!/bin/sh
# sing-box reads certificates once, at start, so copying the files is not
# enough — the node has to be restarted to pick them up.
set -eu
LIVE=/etc/letsencrypt/live/$DOMAIN
[ -f "\$LIVE/fullchain.pem" ] || exit 0
install -m 0644 "\$LIVE/fullchain.pem" "$ROOT/cert.pem"
install -m 0600 "\$LIVE/privkey.pem"   "$ROOT/key.pem"
systemctl is-active --quiet skysbx-node && systemctl restart skysbx-node || true
EOF
    chmod 0755 "$ROOT/certbot-deploy.sh"

    ARGS="certonly --non-interactive --agree-tos -m $EMAIL -d $DOMAIN
          --deploy-hook $ROOT/certbot-deploy.sh --keep-until-expiring"
    if [ -n "$CF_TOKEN" ]; then
        apt-get install -y -qq python3-certbot-dns-cloudflare
        mkdir -p /etc/letsencrypt
        printf 'dns_cloudflare_api_token = %s\n' "$CF_TOKEN" > /etc/letsencrypt/cloudflare.ini
        chmod 600 /etc/letsencrypt/cloudflare.ini
        # shellcheck disable=SC2086
        certbot $ARGS --dns-cloudflare \
            --dns-cloudflare-credentials /etc/letsencrypt/cloudflare.ini \
            --dns-cloudflare-propagation-seconds 30 \
            || warn "certbot failed; Reality and Shadowsocks still work"
    else
        # shellcheck disable=SC2086
        certbot $ARGS --standalone \
            || warn "certbot failed; Reality and Shadowsocks still work"
    fi
    # --keep-until-expiring makes a re-run a no-op, and a no-op does not fire
    # the deploy hook, so copy here too.
    "$ROOT/certbot-deploy.sh" || true
    systemctl enable -q --now certbot.timer 2>/dev/null || true
    [ -f "$ROOT/cert.pem" ] && ok "certificate at $ROOT/cert.pem"
fi

# ─────────────────────────────── service ──────────────────────────────────

say "service"
# The token goes in an environment file rather than the command line, which is
# readable by every process on the host.
cat > "$ROOT/node.env" <<EOF
SKYSBX_PANEL=${PANEL}
SKYSBX_TOKEN=${TOKEN}
SKYSBX_LOG=info
EOF
chmod 600 "$ROOT/node.env"

cat > /etc/systemd/system/skysbx-node.service <<EOF
[Unit]
Description=Veyra Node (embedded sing-box data plane, Xray beside it)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=${ROOT}
EnvironmentFile=${ROOT}/node.env
ExecStart=${ROOT}/skysbx-node
Restart=always
RestartSec=3
LimitNOFILE=1048576

# Binding low ports is what Reality on 443 needs; the rest is for the packet
# path.
AmbientCapabilities=CAP_NET_BIND_SERVICE CAP_NET_ADMIN CAP_NET_RAW
CapabilityBoundingSet=CAP_NET_BIND_SERVICE CAP_NET_ADMIN CAP_NET_RAW
NoNewPrivileges=yes
ProtectSystem=full
ProtectHome=yes
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable -q skysbx-node
# restart, not `enable --now`: on an upgrade the binary has just been replaced
# and --now would leave the old process running.
systemctl restart skysbx-node
install -m 0755 "$BUILD/veyra-node/deploy/veyra-menu.sh" /usr/local/bin/veyra
ok "management command installed: veyra"
sleep 5

if systemctl is-active --quiet skysbx-node; then
    ok "node is running"
else
    warn "node did not start: journalctl -u skysbx-node -n 50"
fi

cat <<EOF

${GRN}Veyra Node
==========
Panel     ${PANEL}
$([ -n "$DOMAIN" ] && echo "Domain    ${DOMAIN}")
Data      ${ROOT}

Logs      journalctl -u skysbx-node -f

The node dials the panel, so it needs no inbound control port and no route from
it. Add inbounds in the panel; they take effect within seconds.${RST}
EOF
