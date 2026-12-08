set -euo pipefail
# Starts the fetch of an OpenShift Virtualization VM's disks and returns at once; the fetch runs detached, so a dropped SSH
# connection does not stop a copy that takes a long time. For each disk, in the order given, it downloads the disk image
# from the VM's export and writes it to its target volume as the bytes arrive: `curl | gzip -dc | dd` for a gzip image,
# `curl | dd` for a raw one. Nothing lands in a file first, so no scratch volume is needed, and a gzip stream is checked
# end to end by gzip itself (a truncated or corrupt stream fails the disk). curl is never retried: a retry would send the
# first bytes into the pipe again. A failed disk fails the fetch, and a resumed move writes every disk again.
#
# The control side sends TARGET_DEVS in the script text; it is not a secret. Standard input holds everything else:
#   TOKEN <base64 of the export's token>
#   RESOLVE <host> <port> <ip>   the normalised host and the address the control side checked, which the download is pinned
#                                to (curl --connect-to connects to that address whatever host a request names; the address
#                                curl really used is checked after each disk; no redirect is followed)
#   CA <base64 of the PEM certificate of the export's route>   optional; without it curl uses the system certificates
#   DISK <device> <gzip|raw> <base64 of the https address of the disk image>   one per disk, boot disk first
# The token is never in this script, a command line or an environment variable: it goes into a header file in a
# memory-backed folder, and curl reads that with -H @file. The file and the certificate are removed on every exit.
# OCPV_STATE, OCPV_SECRETS, OCPV_RUNFS, OCPV_DEV_DIR, OCPV_FILE_TARGETS (1 lets a target be a plain file) and OCPV_POLL are for the tests, which run this script off the worker.
umask 077
state=${OCPV_STATE:-/scratch}
secrets=${OCPV_SECRETS:-/run/v2v-ocpv}
runfs=${OCPV_RUNFS:-/run}
devdir=${OCPV_DEV_DIR:-/dev}
fail() { echo "$1" >&2; exit "${2:-1}"; }

mkdir -p "$state"
# An earlier fetch of this move (a resumed move starts again) is stopped first: two fetches would write one volume.
if [ -f "$state/ocpv.pid" ]; then
  old=$(cat "$state/ocpv.pid" 2>/dev/null || true)
  case "$old" in '' | *[!0-9]*) old= ;; esac
  if [ -n "$old" ] && kill -0 "$old" 2>/dev/null; then
    kill -TERM -- "-$old" 2>/dev/null || kill -TERM "$old" 2>/dev/null || true
    for _ in $(seq 1 30); do kill -0 "$old" 2>/dev/null || break; sleep 1; done
    if kill -0 "$old" 2>/dev/null; then fail "an earlier OpenShift fetch (process $old) is still running"; fi
  fi
fi

# /run is memory-backed on the worker image; if it is not, the token would reach a disk, so nothing is written.
fstype=$(findmnt -n -o FSTYPE "$runfs" 2> /dev/null || true)
[ "$fstype" = tmpfs ] || fail "$runfs is not a tmpfs on this worker (it is '${fstype:-unknown}'), so the export's token is not written" 3

decode() { printf '%s' "$1" | base64 -d 2> /dev/null; }
token= host= port= ip= ca= disks=
while IFS=' ' read -r tag a b c; do
  case "$tag" in
    TOKEN) token=$(decode "$a") || fail "unexpected token" ;;
    RESOLVE)
      case "$a" in '' | *[!A-Za-z0-9.:-]*) fail "unexpected host name" ;; esac
      case "$b" in '' | *[!0-9]*) fail "unexpected port" ;; esac
      case "$c" in '' | *[!0-9a-fA-F:.]*) fail "unexpected address" ;; esac
      host=$a port=$b ip=$c
      ;;
    CA) ca=$(decode "$a") || fail "unexpected certificate" ;;
    DISK)
      case "$a" in '' | *[!a-z0-9]*) fail "unexpected device name" ;; esac
      [ -b "$devdir/$a" ] || [ "${OCPV_FILE_TARGETS:-}" = 1 ] || fail "the target $a ($devdir/$a) is not a block device, so nothing was written"
      case "$b" in gzip | raw) ;; *) fail "unexpected disk format" ;; esac
      url=$(decode "$c") || fail "unexpected disk address"
      case "$url" in
        https://*) ;;
        *) fail "the disk address is not an https address" ;;
      esac
      case "$url" in *[[:space:]]* | *[[:cntrl:]]* | *\"* | *\\*) fail "the disk address holds a character the worker does not accept" ;; esac
      disks="$disks$a $b $c
"
      ;;
    *) fail "unexpected input" ;;
  esac
done
case "$token" in '' | *[[:cntrl:]]* | *[[:space:]]*) fail "unexpected token" ;; esac
[ -n "$host" ] || fail "no checked address was given"
[ -n "$disks" ] || fail "no disks were given"
urlhost=$host
case "$host" in *:*) urlhost="[$host]" ;; esac
while IFS=' ' read -r _ _ u64; do
  [ -n "$u64" ] || continue
  u=$(decode "$u64")
  case "$u" in
    "https://$urlhost/"* | "https://$urlhost:$port/"*) ;;
    *) fail "a disk address is not on the checked host $host" ;;
  esac
done <<< "$disks"
case "$ca" in '' | *-----BEGIN\ CERTIFICATE-----*) ;; *) fail "the certificate is not a PEM certificate" ;; esac
case "$ca" in *[![:print:][:space:]]*) fail "the certificate holds a character the worker does not accept" ;; esac

started=
trap 'if [ -z "$started" ]; then rm -rf "$secrets"; fi' EXIT
rm -rf "$secrets"
mkdir -m 0700 "$secrets"
printf 'x-kubevirt-export-token: %s\n' "$token" > "$secrets/hdr"
token=
if [ -n "$ca" ]; then printf '%s\n' "$ca" > "$secrets/ca.pem"; fi
printf '%s' "$disks" > "$secrets/disks"
printf '%s %s %s\n' "$host" "$port" "$ip" > "$secrets/resolve"
rm -f "$state/ocpv.exit" "$state/ocpv.log" "$state/ocpv.progress" "$state/ocpv.disks" "$state/ocpv.cleared"

# The run script is a quoted heredoc: nothing in it is expanded here.
declare -f zero_range clear_tail > "$state/ocpv-run.sh"
cat >> "$state/ocpv-run.sh" <<'RUN'
set -uo pipefail
umask 077
log=$OCPV_STATE/ocpv.log
exec >> "$log" 2>&1
state=$OCPV_STATE secrets=$OCPV_SECRETS devdir=${OCPV_DEV_DIR:-/dev} poll=${OCPV_POLL:-5}
progress() { printf '%s\n' "$*" > "$state/ocpv.progress.tmp" && mv "$state/ocpv.progress.tmp" "$state/ocpv.progress"; }
# the token file and the certificate go on every exit, success or failure
finish() {
  rm -rf "$secrets"
  echo "$1" > "$state/ocpv.exit.tmp" && mv "$state/ocpv.exit.tmp" "$state/ocpv.exit"
  exit "$1"
}
trap 'echo "the fetch was stopped"; finish 8' TERM INT
unsafe() { echo "the exported disk is not one the worker will take: $(printf '%s' "$1" | tr -cd '[:print:]')"; finish 9; }

disklist=$(cat "$secrets/disks")
IFS=' ' read -r _ pin_port pin_ip < "$secrets/resolve"
case "$pin_ip" in *:*) pin_to="[$pin_ip]" ;; *) pin_to=$pin_ip ;; esac
total=0
while IFS=' ' read -r dev _ _; do
  [ -n "$dev" ] || continue
  n=$(blockdev --getsize64 "$devdir/$dev" 2> /dev/null || echo 0)
  total=$((total + n))
done <<< "$disklist"
ca_opt=()
if [ -f "$secrets/ca.pem" ]; then ca_opt=(--cacert "$secrets/ca.pem"); fi

# bytes is the last "N bytes" count dd printed
bytes() { tr '\r' '\n' < "$1" | grep -o '^[0-9][0-9]* bytes' | tail -n 1 | cut -d' ' -f1; }

written=0
progress "write 0 $total"
while IFS=' ' read -r dev fmt url64; do
  [ -n "$dev" ] || continue
  url=$(printf '%s' "$url64" | base64 -d) || { echo "the disk address for $dev cannot be read"; finish 5; }
  devsize=$(blockdev --getsize64 "$devdir/$dev" 2> /dev/null || echo 0)
  rm -f "$state/ocpv.rc" "$state/ocpv.curl.err" "$state/ocpv.dd.out" "$state/ocpv.gz.err"
  # The data is on stdout, so the address curl connects to goes to stderr (%{stderr}). No redirect is followed: the address
  # was checked as it stands. The empty source host and port of --connect-to match every request, so curl connects to the
  # checked address only, whatever way the host is spelled; SNI and the Host header stay the URL's host. The token is in the
  # header file; the address of a disk carries no secret.
  (
    if [ "$fmt" = gzip ]; then
      curl --silent --show-error --fail --max-redirs 0 --proto =https --connect-to "::$pin_to:$pin_port" \
        --connect-timeout 30 --speed-limit 1024 --speed-time 120 -H "@$secrets/hdr" ${ca_opt[@]+"${ca_opt[@]}"} \
        --write-out '%{stderr}%{remote_ip}\n' --url "$url" 2> "$state/ocpv.curl.err" \
        | gzip -dc 2> "$state/ocpv.gz.err" \
        | dd of="$devdir/$dev" bs=4M iflag=fullblock oflag=direct status=progress 2> "$state/ocpv.dd.out"
      printf '%s %s %s\n' "${PIPESTATUS[0]}" "${PIPESTATUS[1]}" "${PIPESTATUS[2]}" > "$state/ocpv.rc"
    else
      curl --silent --show-error --fail --max-redirs 0 --proto =https --connect-to "::$pin_to:$pin_port" \
        --connect-timeout 30 --speed-limit 1024 --speed-time 120 -H "@$secrets/hdr" ${ca_opt[@]+"${ca_opt[@]}"} \
        --write-out '%{stderr}%{remote_ip}\n' --url "$url" 2> "$state/ocpv.curl.err" \
        | dd of="$devdir/$dev" bs=4M iflag=fullblock oflag=direct status=progress 2> "$state/ocpv.dd.out"
      printf '%s %s %s\n' "${PIPESTATUS[0]}" 0 "${PIPESTATUS[1]}" > "$state/ocpv.rc"
    fi
  ) &
  cpid=$!
  while kill -0 "$cpid" 2> /dev/null; do
    part=$(bytes "$state/ocpv.dd.out" 2> /dev/null)
    part=${part:-0}
    if [ "$devsize" -gt 0 ] && [ "$part" -gt "$devsize" ]; then part=$devsize; fi
    progress "write $((written + part)) $total"
    sleep "$poll"
  done
  wait "$cpid"
  read -r rc_curl rc_gz rc_dd < "$state/ocpv.rc" 2> /dev/null || { echo "the download of $dev left no result"; finish 4; }
  if [ "${rc_dd:-1}" -ne 0 ]; then
    if grep -qi 'no space left' "$state/ocpv.dd.out"; then
      echo "the disk image for $dev does not fit its volume ($devsize bytes)"
      finish 7
    fi
    echo "dd could not write $dev (exit $rc_dd)"
    tr '\r' '\n' < "$state/ocpv.dd.out" | tail -n 3
    finish 6
  fi
  if [ "${rc_gz:-1}" -ne 0 ] && { [ "$rc_curl" -eq 0 ] || [ "$rc_curl" -eq 23 ]; }; then
    echo "gzip could not decompress the disk image for $dev: $(tail -n 2 "$state/ocpv.gz.err" | tr '\n' ' ')"
    finish 11
  fi
  if [ "$rc_curl" -ne 0 ]; then
    echo "the download of the disk image for $dev failed (curl exit $rc_curl): $(grep '^curl' "$state/ocpv.curl.err" | tail -n 2 | tr '\n' ' ')"
    finish 4
  fi
  # the address curl really connected to must be the checked one (an IPv6 address compared without brackets, in lower case)
  remote=$(grep -v '^curl' "$state/ocpv.curl.err" | tail -n 1 | tr -d '[][:space:]' | tr 'A-F' 'a-f')
  want_ip=$(printf '%s' "$pin_ip" | tr 'A-F' 'a-f')
  if [ "$remote" != "$want_ip" ]; then
    echo "curl connected to ${remote:-an unknown address}, not the checked address $want_ip"
    finish 10
  fi
  # an export serves raw disk bytes; a qcow2 file inside would be a container the conversion in place does not follow
  magic=$(head -c 4 "$devdir/$dev" 2> /dev/null | od -An -tx1 | tr -d ' \n')
  [ "$magic" != 514649fb ] || unsafe "the disk image for $dev is a qcow2 file, not raw disk bytes"
  # a volume can be larger than the disk: what lies after the bytes dd wrote is cleared before anything reads the disk
  cleared=$(clear_tail "$devdir/$dev" "$(bytes "$state/ocpv.dd.out")") || { echo "could not clear what lies after the disk on $dev"; finish 6; }
  echo "$dev ${cleared#cleared }" >> "$state/ocpv.cleared"
  written=$((written + devsize))
  echo "$dev $devsize" >> "$state/ocpv.disks"
  progress "write $written $total"
done <<< "$disklist"
sync
progress "done $written $total"
finish 0
RUN
OCPV_STATE="$state" OCPV_SECRETS="$secrets" OCPV_DEV_DIR="${OCPV_DEV_DIR:-/dev}" OCPV_POLL="${OCPV_POLL:-5}" \
  setsid nohup bash "$state/ocpv-run.sh" > /dev/null 2>&1 < /dev/null &
echo $! > "$state/ocpv.pid"
started=1
echo started
