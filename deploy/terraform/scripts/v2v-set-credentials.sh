#!/bin/bash
# Copied from veeam-vpc-restore@14e0e58 deploy/terraform/scripts/vvr-set-credentials.sh; changed: v2vd names, a vcenter
# case, the IC_API_KEY name, v2vd starts when v2v-ready.sh passes, not when three fixed names are set, and --source.
# Gives v2vd the credentials it must not have in Terraform. Values come from standard input (or a hidden prompt on a
# terminal), go into /etc/v2vd.env (a link to a file on the data volume; mode 0640, owner root, group v2vd, so v2vd can
# read it again at a reload), and are never printed.
#   v2v-set-credentials ibm       one line: IC_API_KEY
#   v2v-set-credentials vcenter   two lines: GOVC_USERNAME, then GOVC_PASSWORD
#   v2v-set-credentials vbr       two lines: VBR_USERNAME, then VBR_PASSWORD
#   v2v-set-credentials hyperv    two lines: HYPERV_USERNAME, then HYPERV_PASSWORD
#   v2v-set-credentials ocpv      one line: OCPV_TOKEN
#   v2v-set-credentials classic   one line: CLASSIC_API_KEY, the IBM Cloud API key of a Classic user
#   v2v-set-credentials forget <name>...   removes the V2V_SRC_<NAME>_* login lines of sources that have left the sources
#                                 file. v2vd runs as the v2vd user and cannot write the env file, so after a source goes
#                                 (the log says "has left the sources") root runs this. It refuses a name that is still in the
#                                 sources file or is a legacy name (vcenter, vbr, hyperv, ocpv, classic), and then changes nothing.
# A source kind takes --source <name> when v2vd has several sources of that kind (a sources file named by
# V2V_SOURCES_FILE beside the legacy variables): it then writes V2V_SRC_<NAME>_USERNAME and _PASSWORD, or _TOKEN for
# ocpv and classic (the name in upper case, hyphens as underscores); --source with the kind's own name (vcenter, vbr,
# hyperv, ocpv, classic)
# is the source of the legacy variables above. Without --source: with no source or one source of the kind it writes
# that source's variables (the legacy ones as before, when that is the legacy source); with several it stops, lists
# their names and changes nothing.
# v2vd.service is started (or restarted) when v2v-ready.sh passes, after first boot has finished and installed v2vd.
# A source's login given to a v2vd that is running is applied by systemctl reload v2vd, which does not stop moves; the
# IBM Cloud API key needs a restart, which cancels cold moves in flight.
set -euo pipefail
[ "$(id -u)" = 0 ] || exec sudo "$0" "$@"
# /etc/v2vd.env is a link to a file on the data volume, in a folder owned by root (/var/lib/v2vd/etc); write to that
# file, so the link stays and the credentials survive a replacement of the control VSI. The link is read one level only,
# and the safe writer refuses any link on the way to the file. V2V_ENV, V2V_BIN, V2V_READY, V2V_SAFE_WRITE and
# V2V_ENV_GROUP exist for tests.
ENV=${V2V_ENV:-$(readlink /etc/v2vd.env || echo /etc/v2vd.env)}
SAFE_WRITE=${V2V_SAFE_WRITE:-/usr/local/sbin/v2v-safe-write}
ENV_GROUP=${V2V_ENV_GROUP:-v2vd}
V2VD_BIN=${V2V_BIN:-/usr/local/bin/v2vd}
READY=${V2V_READY:-/usr/local/sbin/v2v-ready.sh}
BOOT_WAIT=${V2V_BOOT_WAIT:-600}        # seconds to wait for first boot to finish
RESTART_WAIT=${V2V_RESTART_WAIT:-8}    # v2vd.service has RestartSec=5; wait a little longer than that

prompt_or_read() { # label, var to fill
  local v
  if [ -t 0 ]; then
    read -rsp "$1: " v; echo >&2
  else
    read -r v || true
  fi
  [ -n "$v" ] || { echo "no value given for $1; nothing changed" >&2; exit 1; }
  printf -v "$2" '%s' "$v"
}

set_var() { # name; the value is in V2V_VALUE
  # the safe writer refuses a link or a folder the v2vd user can write, and sets owner root, group v2vd and mode 0640
  python3 "$SAFE_WRITE" set "$ENV" "$ENV_GROUP" "$1"
}

usage() {
  echo "usage: v2v-set-credentials ibm | vcenter | vbr | hyperv | ocpv | classic [--source <name>] | forget <name>...   (values on standard input)" >&2
  exit 2
}

kind=${1:-}
shift || true
if [ "$kind" = forget ]; then
  [ $# -gt 0 ] || { echo "usage: v2v-set-credentials forget <name>...; nothing changed" >&2; exit 2; }
  listed=$("$READY" --list "$ENV") || { echo "the sources file named by V2V_SOURCES_FILE cannot be read; nothing changed" >&2; exit 1; }
  stems=()
  for n in "$@"; do
    case "$n" in
      vcenter | vbr | hyperv | ocpv | classic)
        echo "$n is a legacy source: its GOVC_*, VBR_*, HYPERV_*, OCPV_* or CLASSIC_* variables are set by Terraform or install.sh, not here; nothing changed" >&2
        exit 1 ;;
    esac
    if ! [[ "$n" =~ ^[a-z0-9][a-z0-9-]{0,62}$ ]]; then
      echo "'$n' is not a source name; nothing changed" >&2
      exit 1
    fi
    if awk -v n="$n" '$1 == n { found = 1 } END { exit !found }' <<< "$listed"; then
      echo "source $n is still in the sources file; remove its entry and reload v2vd first; nothing changed" >&2
      exit 1
    fi
    stems+=("$(printf '%s' "$n" | tr 'a-z-' 'A-Z_')")
  done
  python3 "$SAFE_WRITE" prune "$ENV" "$ENV_GROUP" "${stems[@]}"
  echo "removed the login lines of: $*"
  exit 0
fi
named=false source_name=""
if [ "${1:-}" = --source ]; then
  named=true
  source_name=${2:-}
  shift
  [ $# -eq 0 ] || shift
fi
[ $# -eq 0 ] || usage

case "$kind" in
  ibm)
    if $named; then usage; fi
    prompt_or_read "IBM Cloud API key" k
    V2V_VALUE="$k" set_var IC_API_KEY
    ;;
  vcenter | vbr | hyperv | ocpv | classic)
    case "$kind" in
      vcenter) label=vCenter legacy_url=GOVC_URL legacy=GOVC ;;
      vbr) label=VBR legacy_url=VBR_URL legacy=VBR ;;
      hyperv) label=Hyper-V legacy_url=HYPERV_URL legacy=HYPERV ;;
      ocpv) label=OpenShift legacy_url=OCPV_API_URL legacy=OCPV ;;
      classic) label=Classic legacy_url=CLASSIC_ALLOW_RESCUE legacy=CLASSIC ;;
    esac
    # the sources of this kind: the legacy one, when its address is set, then each of the sources file
    names=()
    if grep -qE "^$legacy_url=(\"..*\"|[^\"].*)\$" "$ENV"; then names+=("$kind"); fi
    listed=$("$READY" --list "$ENV") || { echo "the sources file named by V2V_SOURCES_FILE cannot be read; nothing changed" >&2; exit 1; }
    while read -r n k; do
      if [ -n "$n" ] && [ "$k" = "$kind" ]; then names+=("$n"); fi
    done <<< "$listed"
    list_names() { local IFS=,; echo "${names[*]}" | sed 's/,/, /g'; }
    if $named; then
      found=false
      for n in ${names[@]+"${names[@]}"}; do
        if [ "$n" = "$source_name" ]; then found=true; fi
      done
      if ! $found; then
        if [ ${#names[@]} -eq 0 ]; then
          echo "there is no $kind source named '$source_name', and no $kind source at all; nothing changed" >&2
        else
          echo "there is no $kind source named '$source_name'; the $kind sources are: $(list_names). Name one with --source <name>; nothing changed" >&2
        fi
        exit 1
      fi
    elif [ ${#names[@]} -gt 1 ]; then
      echo "there are ${#names[@]} $kind sources: $(list_names). Name one with --source <name>; nothing changed" >&2
      exit 1
    elif [ ${#names[@]} -eq 1 ]; then
      source_name=${names[0]}
    else
      source_name=$kind
    fi
    if [ "$source_name" = "$kind" ]; then
      prefix=$legacy
    else
      prefix=V2V_SRC_$(printf '%s' "$source_name" | tr 'a-z-' 'A-Z_')
      label="$label $source_name"
    fi
    if [ "$kind" = classic ]; then
      prompt_or_read "$label API key" k
      if [ "$source_name" = "$kind" ]; then
        V2V_VALUE="$k" set_var CLASSIC_API_KEY
      else
        V2V_VALUE="$k" set_var "${prefix}_TOKEN"
      fi
    elif [ "$kind" = ocpv ]; then
      prompt_or_read "$label service account token" k
      V2V_VALUE="$k" set_var "${prefix}_TOKEN"
    else
      prompt_or_read "$label user name" u
      prompt_or_read "$label password" p
      V2V_VALUE="$u" set_var "${prefix}_USERNAME"
      V2V_VALUE="$p" set_var "${prefix}_PASSWORD"
    fi
    ;;
  *)
    usage
    ;;
esac

if ! ready=$("$READY" "$ENV"); then
  echo "saved. $ready"
  exit 0
fi
# A source's login reaches a running v2vd by a reload: its moves go on and it stays the same process. The reload's
# result (applied, or refused with every fault) is in v2vd's journal.
if [ "$kind" != ibm ] && [ "$(systemctl show -p ActiveState --value v2vd.service 2>/dev/null)" = active ]; then
  systemctl reload v2vd.service
  echo "v2vd.service reloaded; running moves go on. It logs what changed, or sources-reload-refused with the reason: journalctl -u v2vd -n 20"
  exit 0
fi
# v2vd is fetched by the first-boot script, so on a new control VSI it may not be there yet. Wait for first boot.
if command -v cloud-init >/dev/null 2>&1; then
  echo "waiting for first boot to finish (cloud-init status --wait, up to ${BOOT_WAIT}s) so v2vd is installed before it starts..."
  cloud-init status --wait >/dev/null 2>&1 &
  ci=$!
  waited=0
  while kill -0 "$ci" 2>/dev/null && [ "$waited" -lt "$BOOT_WAIT" ]; do
    sleep 1
    waited=$((waited + 1))
  done
  if kill -0 "$ci" 2>/dev/null; then
    kill "$ci" 2>/dev/null || true
    echo "first boot did not finish within ${BOOT_WAIT}s. The credentials are saved. See: cloud-init status --long and /var/log/cloud-init-output.log; then run this command again." >&2
    exit 1
  fi
  wait "$ci" 2>/dev/null || true
fi
if [ ! -x "$V2VD_BIN" ]; then
  echo "$V2VD_BIN is missing or not executable: first boot has not installed v2vd. The credentials are saved. See /var/log/cloud-init-output.log; then run this command again." >&2
  exit 1
fi
systemctl enable v2vd.service >/dev/null 2>&1
systemctl restart v2vd.service
sleep "${V2V_START_WAIT:-2}"
if ! systemctl is-active --quiet v2vd.service; then
  # A failed start is restarted by systemd after RestartSec; give that restart time before judging.
  echo "v2vd.service is not up yet; waiting ${RESTART_WAIT}s for systemd's restart..."
  sleep "$RESTART_WAIT"
fi
if systemctl is-active --quiet v2vd.service; then
  echo "v2vd.service is running."
else
  echo "v2vd.service did not stay up. See: journalctl -u v2vd -n 30" >&2
  exit 1
fi
