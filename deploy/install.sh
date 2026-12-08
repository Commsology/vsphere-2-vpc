#!/usr/bin/env bash
# Installs v2vd as a systemd service on the control VSI, or upgrades it in place.
#
#   sudo deploy/install.sh [--sources <sources file>] <v2vd binary> <env file> [<v2v binary>]
#
# --sources copies a sources file (several vCenters, VBR servers and so on; see docs/guide/several-sources.md) to
# /etc/v2vd-sources.yaml (mode 0644, owner root) and names it in V2V_SOURCES_FILE in the env file. Without it, a sources
# file already at that path is kept and the env file is made to name it, so an upgrade never drops sources. The file holds
# no secret; each source's login is in the env file as V2V_SRC_<NAME>_USERNAME, _PASSWORD or _TOKEN.
#
# When v2vd is running and only the sources or their logins change (the same v2vd binary and unit, and no other setting
# changed in the env file), v2vd is reloaded (systemctl reload v2vd), which does not stop moves. Any other change
# restarts it. The env file is installed as /etc/v2vd.env, mode 0640, owner root, group v2vd: v2vd reads it again at a
# reload, and every value in it is already in v2vd's own environment.
#
# The optional v2v binary (make v2v-linux) is installed as /usr/local/bin/v2v. On the control VSI, work with moves
# through v2v with V2V_URL set to this server, or as the service user, giving the data directory because sudo drops
# the environment:
#   sudo -u v2vd v2v --local --data-dir /var/lib/v2vd ...
# A root v2v --local would write files that the service user cannot read.
#
# The control VSI should run Ubuntu 24.04, or another system with systemd 254 or later: the unit's restart delay then
# grows from 5 seconds to 5 minutes while v2vd cannot start. An older systemd ignores that setting and restarts every 5 seconds.
#
# The control VSI must resolve the vCenter name in GOVC_URL (a DNS resolver that knows it, or a line in /etc/hosts).
# v2vd checks this at start and reports vcenter-name-unresolvable or vcenter-unreachable; see docs/guide/settings.md.
#
# For a control VSI with no internet access, install from the bundle (make bundle); see
# docs/guide/install-without-internet.md.
#
# The env file holds the IBM Cloud API key and the vCenter password. This script copies it and never prints it.
set -euo pipefail

SOURCES=""
if [ "${1:-}" = --sources ]; then
  [ "$#" -ge 2 ] || { echo "usage: install.sh [--sources <sources file>] <v2vd binary> <env file> [<v2v binary>]" >&2; exit 2; }
  SOURCES=$2
  shift 2
fi
if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo "usage: install.sh [--sources <sources file>] <v2vd binary> <env file> [<v2v binary>]" >&2
  exit 2
fi
BINARY=$1
ENV_FILE=$2
V2V=${3:-}
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
SOURCES_DEST=/etc/v2vd-sources.yaml

# place_sources <sources file or empty> <destination> <env file>: with a file, copies it to the destination (replacing
# any earlier one) and makes the env file name it; with none, keeps a file already at the destination and adds the name
# to an env file that has none. Reads the env file only to copy its lines to a new file of mode 0640, group v2vd; prints nothing.
place_sources() {
  local src=$1 dest=$2 envf=$3 line has=no tmp
  refuse_link "$dest"
  refuse_link "$envf"
  if [ -n "$src" ]; then
    tmp=$(mktemp "$dest.XXXXXX")
    install -m 0644 "$src" "$tmp"
    chown "${V2V_ROOT_UID:-0}" "$tmp"
    mv -f "$tmp" "$dest"
  fi
  [ -f "$dest" ] || return 0
  tmp=$(mktemp "$envf.XXXXXX")
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      V2V_SOURCES_FILE=*)
        has=yes
        [ -z "$src" ] || continue
        ;;
    esac
    printf '%s\n' "$line" >> "$tmp"
  done < "$envf"
  if [ -n "$src" ] || [ "$has" = no ]; then
    printf 'V2V_SOURCES_FILE=%s\n' "$dest" >> "$tmp"
  fi
  chown "${V2V_ROOT_UID:-0}:${V2V_ENV_GROUP:-v2vd}" "$tmp"
  chmod 0640 "$tmp"
  mv -f "$tmp" "$envf"
}

# refuse_link <file>: stops the install when <file> is a link, or is there but is not a plain file owned by root, so a
# root write to it cannot be redirected. An absent file is fine.
refuse_link() {
  if [ -L "$1" ] || { [ -e "$1" ] && [ -z "$(find "$1" -maxdepth 0 -type f -user "${V2V_ROOT_UID:-0}")" ]; }; then
    echo "$1 is a link, or not a plain file owned by root; install.sh writes it only as a plain file of root. Nothing changed." >&2
    exit 1
  fi
}

# only_sources_changed <new v2vd> <new unit> <new env file> <installed v2vd> <installed unit> <installed env file>:
# succeeds when the binary and the unit are the same and the env files differ at most in the source settings and logins
# (GOVC_*, VBR_*, HYPERV_*, OCPV_*, CLASSIC_*, V2V_SRC_* and V2V_SOURCES_FILE), which a reload applies. Prints nothing.
only_sources_changed() {
  local f line i=0 kept=()
  cmp -s "$1" "$4" && cmp -s "$2" "$5" || return 1
  [ -f "$6" ] || return 1
  for f in "$3" "$6"; do
    kept[i]=""
    while IFS= read -r line || [ -n "$line" ]; do
      case "$line" in
        GOVC_* | VBR_* | HYPERV_* | OCPV_* | CLASSIC_* | V2V_SRC_* | V2V_SOURCES_FILE=*) ;;
        *) kept[i]+="$line"$'\n' ;;
      esac
    done < "$f"
    i=$((i + 1))
  done
  [ "${kept[0]}" = "${kept[1]}" ]
}

if [ "$(id -u)" -ne 0 ]; then
  echo "install.sh must run as root" >&2
  exit 1
fi
[ -f "$BINARY" ] || { echo "no v2vd binary at $BINARY" >&2; exit 1; }
[ -z "$V2V" ] || [ -f "$V2V" ] || { echo "no v2v binary at the third argument" >&2; exit 1; }
[ -f "$ENV_FILE" ] || { echo "no env file at the second argument" >&2; exit 1; }
[ -z "$SOURCES" ] || [ -f "$SOURCES" ] || { echo "no sources file at the --sources argument" >&2; exit 1; }

# On an upgrade the service is already running the old binary.
WAS_ACTIVE=no
systemctl is-active --quiet v2vd && WAS_ACTIVE=yes
RELOAD=no
if [ "$WAS_ACTIVE" = yes ] && only_sources_changed "$BINARY" "$HERE/v2vd.service" "$ENV_FILE" /usr/local/bin/v2vd /etc/systemd/system/v2vd.service /etc/v2vd.env; then
  RELOAD=yes
fi

# The service user owns the data directory and nothing else; it has no login.
id -u v2vd >/dev/null 2>&1 || useradd --system --home-dir /var/lib/v2vd --shell /usr/sbin/nologin v2vd
install -d -m 0700 -o v2vd -g v2vd /var/lib/v2vd

install -m 0755 -o root -g root "$BINARY" /usr/local/bin/v2vd
if [ -n "$V2V" ]; then
  install -m 0755 -o root -g root "$V2V" /usr/local/bin/v2v
fi
# The env file is made under a new name (mktemp makes it exclusively) in /etc, owned by root, and renamed over the old
# one, which must not be a link.
refuse_link /etc/v2vd.env
ENV_TMP=$(mktemp /etc/v2vd.env.XXXXXX)
install -m 0640 -o root -g v2vd "$ENV_FILE" "$ENV_TMP"
mv -f "$ENV_TMP" /etc/v2vd.env
place_sources "$SOURCES" "$SOURCES_DEST" /etc/v2vd.env
install -m 0644 -o root -g root "$HERE/v2vd.service" /etc/systemd/system/v2vd.service

# With private endpoints, say now whether moves will be able to tag what they make (it warns; it never stops here).
if [ -f "$HERE/check-tagging.sh" ]; then
  bash "$HERE/check-tagging.sh" /etc/v2vd.env || true
fi

systemctl daemon-reload
systemctl enable --now v2vd
# Restart an already running service so the new binary runs. systemd waits for every move to finish its stop first.
# A warm move that is copying is left running and the new v2vd resumes it; a cold move in flight is cancelled and
# tidied, so it is lost and must be started again (the restart waits for that tidy-up, a few minutes); a move past its
# stop falls back. A Veeam move is left as a crash would leave it, after VBR withdraws its presentation (at most one
# minute): the new v2vd removes what it made and ends it as veeam-move-interrupted, so start it again.
if [ "$RELOAD" = yes ]; then
  echo "v2vd is running and only its sources or logins changed: reloading it, which does not stop moves. Its journal (journalctl -u v2vd -n 20) shows what changed, or why the reload was not applied." >&2
  systemctl reload v2vd
elif [ "$WAS_ACTIVE" = yes ]; then
  echo "v2vd is running: restarting it cancels and tidies any cold move in flight, ends any Veeam move as interrupted; warm moves are resumed." >&2
  systemctl restart v2vd
fi
echo "v2vd is installed and running. Its journal shows the certificate fingerprint: journalctl -u v2vd"
