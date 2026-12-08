set -euo pipefail
# Starts the fetch of an OVA and returns at once; the fetch runs detached, so a dropped SSH connection does not stop a
# download that takes a long time. It downloads the OVA to the scratch volume, checks its SHA-256 when one is given,
# and writes each disk, in the order given, onto its target volume with qemu-img.
#
# The control side sends SHA256, TOTAL_BYTES, SCRATCH_BYTES, TARGET_DEVS and WHOLE_DRIVE (1 when the targets are bare
# metal drives, which are written whole, zeros included) in the script text; none is a secret.
# Standard input holds the secrets and the disks: first "URL <the https address>", then, "RESOLVE
# <host> <port> <ip>", the normalised host and the address the control side checked, which the download is pinned to
# (curl --connect-to connects to that address whatever host a request names, and the address curl really used is checked
# after the download; no redirect is followed); then one "DISK <device> <base64 of the OVA member's file name>" per disk,
# boot disk first. The address holds a pre-signed signature in its query, so it
# is never in this script, a command line or an environment variable: it goes into a curl configuration file in a
# memory-backed folder, and curl reads that. OVA_STATE, OVA_SECRETS, OVA_SCRATCH, OVA_DEV_DIR, OVA_FILE_TARGETS (1 lets a target be a plain file) and OVA_POLL are for the
# tests, which run this script off the worker.
umask 077
state=${OVA_STATE:-/scratch}
secrets=${OVA_SECRETS:-/run/v2v-ova}
scratch=${OVA_SCRATCH:-/mnt/v2v-scratch}
devdir=${OVA_DEV_DIR:-/dev}
fail() { echo "$1" >&2; exit "${2:-1}"; }

mkdir -p "$state"
# An earlier fetch of this move (a resumed move starts again) is stopped first: two fetches would write one volume.
if [ -f "$state/ova.pid" ]; then
  old=$(cat "$state/ova.pid" 2>/dev/null || true)
  case "$old" in '' | *[!0-9]*) old= ;; esac
  if [ -n "$old" ] && kill -0 "$old" 2>/dev/null; then
    kill -TERM -- "-$old" 2>/dev/null || kill -TERM "$old" 2>/dev/null || true
    for _ in $(seq 1 30); do kill -0 "$old" 2>/dev/null || break; sleep 1; done
    if kill -0 "$old" 2>/dev/null; then fail "an earlier OVA fetch (process $old) is still running"; fi
  fi
fi

tag= url=
IFS=' ' read -r tag url || true
[ "$tag" = URL ] || fail "unexpected input"
case "$url" in
  https://*) ;;
  *) fail "the OVA address is not an https address" ;;
esac
case "$url" in
  *[[:space:]]* | *\"* | *\\*) fail "the OVA address holds a character the worker does not accept" ;;
esac

started=
trap 'if [ -z "$started" ]; then rm -rf "$secrets"; fi' EXIT
rm -rf "$secrets"
mkdir -m 0700 "$secrets"
printf 'url = "%s"\n' "$url" > "$secrets/curl.cfg"
: > "$secrets/disks"
: > "$secrets/resolve"
while IFS=' ' read -r tag a b c; do
  case "$tag" in
    RESOLVE)
      case "$a" in '' | *[!A-Za-z0-9.:-]*) fail "unexpected host name" ;; esac
      case "$b" in '' | *[!0-9]*) fail "unexpected port" ;; esac
      case "$c" in '' | *[!0-9a-fA-F:.]*) fail "unexpected address" ;; esac
      printf '%s %s %s\n' "$a" "$b" "$c" > "$secrets/resolve"
      ;;
    DISK)
      case "$a" in '' | *[!a-z0-9]*) fail "unexpected device name" ;; esac
      [ -b "$devdir/$a" ] || [ "${OVA_FILE_TARGETS:-}" = 1 ] || fail "the target $a ($devdir/$a) is not a block device, so nothing was written"
      case "$b" in '' | *[!A-Za-z0-9+/=]*) fail "unexpected file name" ;; esac
      printf '%s %s\n' "$a" "$b" >> "$secrets/disks"
      ;;
    *) fail "unexpected input" ;;
  esac
done
[ -s "$secrets/disks" ] || fail "no disks were given"
[ -s "$secrets/resolve" ] || fail "no checked address was given"

# The scratch volume is the one unused disk of the size asked for. The target volumes are excluded by name.
if ! findmnt -n "$scratch" > /dev/null 2>&1; then
  want=${SCRATCH_BYTES:-0}
  found=
  for name in $(lsblk -dn -b -o NAME,SIZE | awk -v s="$want" '$2 == s { print $1 }'); do
    case " ${TARGET_DEVS:-} " in *" $name "*) continue ;; esac
    [ "$(lsblk -n -o NAME "/dev/$name" | wc -l)" = 1 ] || continue
    [ -z "$(lsblk -n -o MOUNTPOINT "/dev/$name" | tr -d '[:space:]')" ] || continue
    found="$found $name"
  done
  # shellcheck disable=SC2086
  set -- $found
  [ $# -eq 1 ] || fail "the worker has $# unused disks of $want bytes; it needs exactly one, the scratch volume" 7
  mkfs.ext4 -F -q -m 0 -E lazy_itable_init=1,lazy_journal_init=1 "/dev/$1" || fail "could not make a file system on the scratch volume /dev/$1" 7
  mkdir -p "$scratch"
  mount "/dev/$1" "$scratch" || fail "could not mount the scratch volume /dev/$1" 7
fi
mkdir -p "$scratch/disks"
rm -f "$state/ova.exit" "$state/ova.log" "$state/ova.progress" "$state/ova.disks" "$state/ova.cleared" "$state/convert.out"

# The run script is a quoted heredoc: nothing in it is expanded here.
declare -f zero_range clear_tail > "$state/ova-run.sh"
cat >> "$state/ova-run.sh" <<'RUN'
set -uo pipefail
umask 077
log=$OVA_STATE/ova.log
exec >> "$log" 2>&1
state=$OVA_STATE secrets=$OVA_SECRETS scratch=$OVA_SCRATCH devdir=${OVA_DEV_DIR:-/dev} poll=${OVA_POLL:-5}
progress() { printf '%s\n' "$*" > "$state/ova.progress.tmp" && mv "$state/ova.progress.tmp" "$state/ova.progress"; }
# The scratch files and the address go on every exit, success or failure.
finish() {
  rm -rf "$secrets" "$scratch/ova.tar" "$scratch/disks"
  echo "$1" > "$state/ova.exit.tmp" && mv "$state/ova.exit.tmp" "$state/ova.exit"
  exit "$1"
}
trap 'echo "the fetch was stopped"; finish 8' TERM INT
size() { if [ -f "$1" ]; then wc -c < "$1" | tr -d ' '; else echo 0; fi; }

disklist=$(cat "$secrets/disks")
IFS=' ' read -r _ pin_port pin_ip < "$secrets/resolve"
total=0
allowed=
while IFS=' ' read -r dev name64; do
  [ -n "$dev" ] || continue
  n=$(blockdev --getsize64 "$devdir/$dev" 2> /dev/null || echo 0)
  total=$((total + n))
  allowed="$allowed$(printf '%s' "$name64" | base64 -d 2> /dev/null)
"
done <<< "$disklist"
# a member, or an image, that reaches outside itself is refused before anything is written
unsafe() { echo "the OVA holds a member the worker will not take: $(printf '%s' "$1" | tr -cd '[:print:]')"; finish 9; }

progress "download 0 ${TOTAL_BYTES:-0}"
# no redirect is followed: the address was checked as it stands, and a pre-signed address does not redirect. The empty
# source host and port of --connect-to match every request, so curl connects to the checked address only, whatever
# way the host is spelled; SNI and the Host header stay the URL's host. curl writes the address it connected to to
# "$state/ova.remote".
case "$pin_ip" in *:*) pin_to="[$pin_ip]" ;; *) pin_to=$pin_ip ;; esac
dl() {
  curl --config "$secrets/curl.cfg" --silent --show-error --fail --max-redirs 0 --proto =https --proto-redir =https \
    --connect-to "::$pin_to:$pin_port" --write-out '%{remote_ip}' \
    --retry 5 --retry-delay 5 --retry-connrefused --continue-at - --output "$scratch/ova.tar"
}
dl > "$state/ova.remote" &
cpid=$!
while kill -0 "$cpid" 2> /dev/null; do
  progress "download $(size "$scratch/ova.tar") ${TOTAL_BYTES:-0}"
  sleep "$poll"
done
wait "$cpid"
rc=$?
if [ "$rc" -ne 0 ]; then echo "the download failed (curl exit $rc)"; finish 4; fi
progress "download $(size "$scratch/ova.tar") $(size "$scratch/ova.tar")"
rm -f "$secrets/curl.cfg"
# the address curl really connected to must be the checked one (an IPv6 address compared without brackets, in lower case)
remote=$(tr -d '[][:space:]' < "$state/ova.remote" | tr 'A-F' 'a-f')
want_ip=$(printf '%s' "$pin_ip" | tr 'A-F' 'a-f')
if [ "$remote" != "$want_ip" ]; then
  echo "curl connected to ${remote:-an unknown address}, not the checked address $want_ip"
  finish 10
fi

if [ -n "${SHA256:-}" ]; then
  progress "verify 0 $(size "$scratch/ova.tar")"
  want=$(printf '%s' "$SHA256" | tr 'A-F' 'a-f')
  got=$(sha256sum "$scratch/ova.tar" | cut -d' ' -f1 | tr 'A-F' 'a-f')
  if [ "$got" != "$want" ]; then echo "sha256 mismatch: want $want got $got"; finish 3; fi
fi

re='^[A-Za-z0-9_+][A-Za-z0-9._+ -]*$'
# every member must be a regular file with a plain name that is a disk of the plan or a descriptor file
names=$(tar -tf "$scratch/ova.tar") || { echo "the OVA cannot be read as a tar file"; finish 5; }
verbose=$(tar -tvf "$scratch/ova.tar") || { echo "the OVA cannot be read as a tar file"; finish 5; }
[ "$(printf '%s\n' "$names" | wc -l)" = "$(printf '%s\n' "$verbose" | wc -l)" ] || unsafe "the member list is not one name to a line"
while IFS= read -r line; do
  case "$line" in -*) ;; *) unsafe "$line is not a regular file" ;; esac
done <<< "$verbose"
while IFS= read -r m; do
  [[ $m =~ $re ]] || unsafe "the member name $m is not a plain file name"
  case "$m" in *.ovf | *.mf | *.cert | *.nvram) continue ;; esac
  printf '%s\n' "$allowed" | grep -Fx -- "$m" > /dev/null || unsafe "$m is not a file the OVF references as a disk of the plan"
done <<< "$names"
written=0
while IFS=' ' read -r dev name64; do
  [ -n "$dev" ] || continue
  name=$(printf '%s' "$name64" | base64 -d) || { echo "the file name of the disk for $dev cannot be read"; finish 5; }
  [[ $name =~ $re ]] || { echo "the OVA disk file name is not one the worker accepts"; finish 5; }
  progress "write $written $total"
  tar -tf "$scratch/ova.tar" | grep -Fx -- "$name" > /dev/null || { echo "the OVA holds no disk file named $name"; finish 5; }
  tar -xf "$scratch/ova.tar" -C "$scratch/disks" --no-same-owner --no-same-permissions -- "$name" || { echo "could not extract the disk file $name from the OVA"; finish 5; }
  file="$scratch/disks/$name"
  { [ -f "$file" ] && [ ! -L "$file" ]; } || unsafe "$name is not a regular file once extracted"
  # a VMDK may name any file on the worker as an extent or a backing file; an OVA's disk has one extent, itself, and no
  # backing file (the rule of worker.CheckImageInfo, applied line by line to qemu-img's own description of the image:
  # any file name that is not the member file itself, or any backing file, is refused)
  # only standard output is read as the description; standard error is kept apart, so nothing qemu-img warns about
  # can be read as part of it
  qerr=$(mktemp)
  info=$(qemu-img info --output=json -f vmdk "$file" 2> "$qerr") || { echo "qemu-img could not read $name: $(tail -n 2 "$qerr")"; rm -f "$qerr"; finish 6; }
  rm -f "$qerr"
  # qemu-img info JSON is read as JSON, not as text: newer qemu lists the file layer as a child with its own "format" and
  # "filename" before the image's own. The top-level format is the one that counts; every key ending in "filename"
  # (a backing file, an extent, a child) must be plain "filename" and the disk file itself (the rule of worker.CheckDiskInfo)
  verdict=$(printf '%s' "$info" | python3 -I -c '
import json, sys
fmt, file = sys.argv[1], sys.argv[2]
text = sys.stdin.read()
j = json.loads(text)
if not isinstance(j, dict): sys.exit(1)
if j.get("format") != fmt:
    print("format " + str(j.get("format"))); sys.exit(0)
seen = []
def walk(o):
    if isinstance(o, dict):
        for k, v in o.items():
            if k.endswith("filename"):
                seen.append((k, v))
            walk(v)
    elif isinstance(o, list):
        for v in o:
            walk(v)
walk(j)
if any(k != "filename" for k, _ in seen): print("backing")
elif any(v != file for _, v in seen): print("foreign")
elif not seen: print("none")
else: print("ok %d" % j.get("virtual-size", 0))
' "vmdk" "$file" 2> /dev/null) || verdict=unreadable
  case "$verdict" in
    ok\ *) ;;
    format*) unsafe "$name is not a VMDK" ;;
    backing) unsafe "the image $name names a backing file" ;;
    foreign) unsafe "the image $name has an extent that is not the disk file itself" ;;
    none) unsafe "the image $name names no file" ;;
    *) unsafe "qemu-img gave no readable description of $name" ;;
  esac
  devsize=$(blockdev --getsize64 "$devdir/$dev" 2> /dev/null || echo 0)
  # -f vmdk names the format, so the image's own header is never asked what it is
  # a bare metal drive holds the stock image's data: -S 0 writes the zeros too, so none of it is left under the disk
  zero=()
  if [ "${WHOLE_DRIVE:-}" = 1 ]; then zero=(-S 0); fi
  qemu-img convert -p ${zero[@]+"${zero[@]}"} -f vmdk -O raw "$scratch/disks/$name" "$devdir/$dev" > "$state/convert.out" 2>&1 &
  qpid=$!
  while kill -0 "$qpid" 2> /dev/null; do
    pct=$(tr '\r' '\n' < "$state/convert.out" | grep -o '[0-9.]*/100%' | tail -n 1 | cut -d/ -f1)
    part=$(awk -v p="${pct:-0}" -v s="$devsize" 'BEGIN { printf "%d", p * s / 100 }')
    progress "write $((written + part)) $total"
    sleep "$poll"
  done
  wait "$qpid"
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "qemu-img could not write $name onto $dev (exit $rc)"
    tr '\r' '\n' < "$state/convert.out" | tail -n 4
    finish 6
  fi
  rm -f "$scratch/disks/$name"
  # a volume or drive can be larger than the disk: what lies after the disk's bytes is cleared before anything reads the disk. A
  # bare metal drive is reused between runs, so it can end in the backup partition table of the guest it held before (#581).
  cleared=$(clear_tail "$devdir/$dev" "${verdict#ok }") || { echo "could not clear what lies after the disk on $dev"; finish 6; }
  echo "$dev ${cleared#cleared }" >> "$state/ova.cleared"
  written=$((written + devsize))
  echo "$dev $devsize" >> "$state/ova.disks"
  progress "write $written $total"
done <<< "$disklist"
sync
progress "done $written $total"
finish 0
RUN
OVA_STATE="$state" OVA_SECRETS="$secrets" OVA_SCRATCH="$scratch" OVA_DEV_DIR="${OVA_DEV_DIR:-/dev}" OVA_POLL="${OVA_POLL:-5}" \
  SHA256="${SHA256:-}" TOTAL_BYTES="${TOTAL_BYTES:-0}" WHOLE_DRIVE="${WHOLE_DRIVE:-}" setsid nohup bash "$state/ova-run.sh" > /dev/null 2>&1 < /dev/null &
echo $! > "$state/ova.pid"
started=1
echo started
