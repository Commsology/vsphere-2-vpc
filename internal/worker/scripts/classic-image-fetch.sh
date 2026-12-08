set -euo pipefail
# Starts the fetch of one disk of a Classic server that was captured into an image and exported to Object Storage (way I),
# and returns at once; the fetch runs detached, so a dropped SSH connection does not stop a copy that takes a long time. It
# downloads the exported VHD from the direct Object Storage endpoint onto the scratch volume, then writes it whole onto its
# target device with qemu-img, zeros too (-S 0). The VHD is read with force_size_calc=current_size: qemu-img sizes a dynamic
# VHD from its CHS geometry, which can be 1.6 MB short of the real disk and cuts off the NTFS backup boot sector (finding
# S-515). What lies on the target after the disk's bytes is then zeroed (clear_tail, from clear-tail.sh, which the control side
# puts in front of this script). The downloaded file is removed when the fetch ends.
#
# The control side sends these in the script text; none is a secret: TARGET (a device name without /dev), HOST (the direct
# endpoint), BUCKET, KEY (the object), OBJECT_BYTES (the size of the object, for progress) and DISK_BYTES (the disk's current
# size, read from the VHD footer by the control side; the fetch refuses a file that qemu-img sizes differently). Standard input
# holds the one secret: "TOKEN <base64 of an IAM access token>". The token goes into a header file in a memory-backed folder,
# which curl reads with -H @file; it is never in this script, a command line or an environment variable, and the file is
# removed as soon as the download ends, and on every exit. curl is never retried: a retry would send the first bytes again.
# CL_STATE, CL_SECRETS, CL_RUNFS, CL_DEV_DIR, CL_FILE_TARGETS (1 lets a target be a plain file) and CL_POLL are for the tests,
# which run this script off the worker. The state files are those of classic-fetch.sh, so classic-status.sh and
# classic-cleanup.sh serve this fetch too.
umask 077
state=${CL_STATE:-/scratch}
secrets=${CL_SECRETS:-/run/v2v-classic}
runfs=${CL_RUNFS:-/run}
devdir=${CL_DEV_DIR:-/dev}
fail() { echo "$1" >&2; exit "${2:-1}"; }

case "${TARGET:-}" in '' | *[!a-z0-9]*) fail "unexpected target name" ;; esac
case "${HOST:-}" in '' | *[!A-Za-z0-9.-]*) fail "unexpected host name" ;; esac
case "${BUCKET:-}" in '' | *[!a-z0-9.-]*) fail "unexpected bucket name" ;; esac
case "${KEY:-}" in '' | *[!A-Za-z0-9._/-]* | *..* | /*) fail "unexpected object name" ;; esac
case "${OBJECT_BYTES:-}" in '' | *[!0-9]*) fail "unexpected object size" ;; esac
case "${DISK_BYTES:-}" in '' | *[!0-9]*) fail "unexpected disk size" ;; esac
[ "$DISK_BYTES" -gt 0 ] || fail "the disk size is 0"
[ -b "$devdir/$TARGET" ] || [ "${CL_FILE_TARGETS:-}" = 1 ] || fail "the target $TARGET ($devdir/$TARGET) is not a block device, so nothing was written"

mkdir -p "$state"
# An earlier fetch is stopped first: two fetches would write one volume.
if [ -f "$state/classic.pid" ]; then
  old=$(cat "$state/classic.pid" 2> /dev/null || true)
  case "$old" in '' | *[!0-9]*) old= ;; esac
  if [ -n "$old" ] && kill -0 "$old" 2> /dev/null; then
    kill -TERM -- "-$old" 2> /dev/null || kill -TERM "$old" 2> /dev/null || true
    for _ in $(seq 1 30); do kill -0 "$old" 2> /dev/null || break; sleep 1; done
    if kill -0 "$old" 2> /dev/null; then fail "an earlier Classic fetch (process $old) is still running"; fi
  fi
fi

# /run is memory-backed on the worker image; if it is not, the token would reach a disk, so nothing is written.
fstype=$(findmnt -n -o FSTYPE "$runfs" 2> /dev/null || true)
[ "$fstype" = tmpfs ] || fail "$runfs is not a tmpfs on this worker (it is '${fstype:-unknown}'), so the Object Storage token is not written" 3

token=
while IFS=' ' read -r tag a _; do
  case "$tag" in
    TOKEN) token=$(printf '%s' "$a" | base64 -d 2> /dev/null) || fail "unexpected token" ;;
    *) fail "unexpected input" ;;
  esac
done
case "$token" in '' | *[[:cntrl:]]* | *[[:space:]]*) fail "unexpected token" ;; esac

rm -f "$state/classic.exit" "$state/classic.log" "$state/classic.progress" "$state/classic.disks" "$state/classic.cleared" "$state/classic-convert.out" "$state/classic-image.vhd"
mkdir -p "$secrets"
printf 'Authorization: Bearer %s\n' "$token" > "$secrets/auth"

# The run script is a quoted heredoc: nothing in it is expanded here.
declare -f zero_range clear_tail > "$state/classic-run.sh"
cat >> "$state/classic-run.sh" <<'RUN'
set -uo pipefail
umask 077
log=$CL_STATE/classic.log
exec >> "$log" 2>&1
state=$CL_STATE secrets=$CL_SECRETS devdir=${CL_DEV_DIR:-/dev} poll=${CL_POLL:-5}
file=$state/classic-image.vhd
progress() { printf '%s\n' "$*" > "$state/classic.progress.tmp" && mv "$state/classic.progress.tmp" "$state/classic.progress"; }
finish() {
  rm -f "$secrets/auth" "$file"
  echo "$1" > "$state/classic.exit.tmp" && mv "$state/classic.exit.tmp" "$state/classic.exit"
  exit "$1"
}
trap 'echo "the fetch was stopped"; finish 8' TERM INT
opts="driver=vpc,force_size_calc=current_size,file.filename=$file"

progress "download 0 $OBJECT_BYTES"
curl --fail --silent --show-error --proto '=https' --tlsv1.2 --max-redirs 0 -H "@$secrets/auth" -o "$file" --url "https://$HOST/$BUCKET/$KEY" 2> "$state/classic-convert.out" &
cpid=$!
while kill -0 "$cpid" 2> /dev/null; do
  have=$(wc -c < "$file" 2> /dev/null | tr -d ' ')
  progress "download ${have:-0} $OBJECT_BYTES"
  sleep "$poll"
done
wait "$cpid"
rc=$?
rm -f "$secrets/auth"
if [ "$rc" -ne 0 ]; then
  echo "the exported disk could not be downloaded from $HOST (curl exit $rc)"
  tail -n 4 "$state/classic-convert.out"
  finish 4
fi
progress "download $OBJECT_BYTES $OBJECT_BYTES"

# qemu-img 8 and later list the file under "children" first, with the file's own size; the disk's size is the top-level one.
virtual=$(qemu-img info --output=json --image-opts "$opts" 2> /dev/null | python3 -c 'import sys, json; print(json.load(sys.stdin).get("virtual-size", ""))' 2> /dev/null)
if [ -z "$virtual" ]; then echo "the downloaded file is not a disk image qemu-img can read"; finish 5; fi
if [ "$virtual" -ne "$DISK_BYTES" ]; then
  echo "the exported disk is $virtual bytes by qemu-img and $DISK_BYTES bytes by its footer"
  finish 9
fi
dstsize=$(blockdev --getsize64 "$devdir/$TARGET" 2> /dev/null || echo 0)
if [ "${dstsize:-0}" -gt 0 ] && [ "$virtual" -gt "$dstsize" ]; then
  echo "the disk is $virtual bytes and its target $TARGET holds $dstsize"
  finish 7
fi
progress "write 0 $virtual"
qemu-img convert -p -n -S 0 --image-opts "$opts" -O raw "$devdir/$TARGET" > "$state/classic-convert.out" 2>&1 &
qpid=$!
while kill -0 "$qpid" 2> /dev/null; do
  pct=$(tr '\r' '\n' < "$state/classic-convert.out" | grep -o '[0-9.]*/100%' | tail -n 1 | cut -d/ -f1)
  part=$(awk -v p="${pct:-0}" -v s="$virtual" 'BEGIN { printf "%d", p * s / 100 }')
  progress "write $part $virtual"
  sleep "$poll"
done
wait "$qpid"
rc=$?
if [ "$rc" -ne 0 ]; then
  echo "qemu-img could not write the disk onto $TARGET (exit $rc)"
  tr '\r' '\n' < "$state/classic-convert.out" | tail -n 4
  finish 6
fi
cleared=$(clear_tail "$devdir/$TARGET" "$virtual") || { echo "could not clear what lies after the disk on $TARGET"; finish 6; }
echo "$TARGET $virtual" >> "$state/classic.disks"
echo "$TARGET ${cleared#cleared }" >> "$state/classic.cleared"
sync
progress "done $virtual $virtual"
finish 0
RUN
# The run script is a separate process, and the settings arrive as plain assignments, so they are passed on here.
export TARGET HOST BUCKET KEY OBJECT_BYTES DISK_BYTES
CL_STATE="$state" CL_SECRETS="$secrets" CL_DEV_DIR="$devdir" CL_POLL="${CL_POLL:-5}" setsid nohup bash "$state/classic-run.sh" > /dev/null 2>&1 < /dev/null &
echo $! > "$state/classic.pid"
echo started
