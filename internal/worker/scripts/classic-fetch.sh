set -euo pipefail
# Starts the fetch of a Classic server's disks and returns at once; the fetch runs detached, so a dropped SSH connection does
# not stop a copy that takes a long time. Each source device /dev/csrc<n> (read-only, from classic-attach.sh) is copied onto
# its target device in the order given, by v2v-reader. For each disk, `v2v-reader classic-list` reads the partition table and
# lists the blocks each ext4 filesystem uses from its own block bitmaps (no mount, no kernel list); every byte outside those
# filesystems is listed, zeros too. An XFS partition, and an ext4 partition whose bitmaps cannot be trusted (a journal that
# needs recovery, an unknown feature), is listed whole. When no list can be made, the disk is listed whole and copied whole.
# Then `v2v-reader classic-copy` writes the listed bytes and runs `e2fsck -fn` on each ext4 partition it copied by a list; one
# that is not clean is copied again whole. Bytes that are not listed are not written, except on the boot disk, where the gaps
# inside its first 64 GiB (the stock image's area) are zeroed.
# What lies on the target after the disk's bytes is then zeroed (clear_tail, from clear-tail.sh, which the control side puts
# in front of this script).
#
# PAIRS is "<source>:<target>:<boot>" triples in the script text, such as "csrc0:vdb:1 csrc2:vdc:0", where boot is 1 for the
# guest's boot disk and 0 for any other; nothing in it is a secret. The fetch uses no password and no key. CL_STATE,
# CL_DEV_DIR, CL_FILE_TARGETS (1 lets a target be a plain file) and READER (the v2v-reader program) are for the tests, which
# run this script off the worker.
umask 077
state=${CL_STATE:-/scratch}
devdir=${CL_DEV_DIR:-/dev}
fail() { echo "$1" >&2; exit "${2:-1}"; }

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

pairs=
for p in ${PAIRS:-}; do
  src=${p%%:*} rest=${p#*:}
  dst=${rest%%:*} boot=0
  case "$rest" in *:*) boot=${rest#*:} ;; esac
  case "$src" in csrc[0-9] | csrc[0-9][0-9] | csrc[0-9][0-9][0-9]) ;; *) fail "unexpected source name" ;; esac
  case "$dst" in '' | *[!a-z0-9]*) fail "unexpected target name" ;; esac
  case "$boot" in 0 | 1) ;; *) fail "unexpected boot flag" ;; esac
  [ -b "$devdir/$src" ] || [ "${CL_FILE_TARGETS:-}" = 1 ] || fail "the source $src is not a block device on the worker, so nothing was written"
  [ -b "$devdir/$dst" ] || [ "${CL_FILE_TARGETS:-}" = 1 ] || fail "the target $dst ($devdir/$dst) is not a block device, so nothing was written"
  pairs="$pairs$src $dst $boot
"
done
[ -n "$pairs" ] || fail "no disks were given"
rm -f "$state/classic.exit" "$state/classic.log" "$state/classic.progress" "$state/classic.disks" "$state/classic.cleared" "$state"/classic.extents.*
printf '%s' "$pairs" > "$state/classic.pairs"

# The run script is a quoted heredoc: nothing in it is expanded here.
declare -f zero_range clear_tail > "$state/classic-run.sh"
cat >> "$state/classic-run.sh" <<'RUN'
set -uo pipefail
umask 077
log=$CL_STATE/classic.log
exec >> "$log" 2>&1
state=$CL_STATE devdir=${CL_DEV_DIR:-/dev} reader=${READER:-/usr/local/bin/v2v-reader}
progress() { printf '%s\n' "$*" > "$state/classic.progress.tmp" && mv "$state/classic.progress.tmp" "$state/classic.progress"; }
finish() {
  echo "$1" > "$state/classic.exit.tmp" && mv "$state/classic.exit.tmp" "$state/classic.exit"
  exit "$1"
}
trap 'echo "the fetch was stopped"; finish 8' TERM INT
size() { blockdev --getsize64 "$devdir/$1" 2> /dev/null || echo 0; }

pairs=$(cat "$state/classic.pairs")
sizes=0
while IFS=' ' read -r src _ _; do
  [ -n "$src" ] || continue
  sizes=$((sizes + $(size "$src")))
done <<< "$pairs"
progress "write 0 $sizes"

# Every disk is checked and listed first, so that the progress total is the bytes that will be written.
total=0 n=0 counts=()
while IFS=' ' read -r src dst boot; do
  [ -n "$src" ] || continue
  srcsize=$(size "$src")
  dstsize=$(size "$dst")
  if [ "${srcsize:-0}" -le 0 ]; then echo "the source $src cannot be read"; finish 5; fi
  if [ "${dstsize:-0}" -gt 0 ] && [ "$srcsize" -gt "$dstsize" ]; then
    echo "the source $src is $srcsize bytes and its target $dst holds $dstsize"
    finish 7
  fi
  head -c 4096 "$devdir/$src" > /dev/null 2>&1 || { echo "the source $src cannot be read"; finish 5; }
  listed=$("$reader" classic-list "$devdir/$src" "$boot" "$state/classic.extents.$n")
  rc=$?
  if [ "$rc" -eq 5 ]; then echo "the source $src cannot be read"; finish 5; fi
  if [ "$rc" -ne 0 ]; then echo "could not list the blocks of $src to copy (exit $rc)"; finish 6; fi
  bytes=${listed%% *}
  case "$bytes" in '' | *[!0-9]*) echo "the list of $src gave no byte count: $listed"; finish 6 ;; esac
  echo "$src: $bytes of its $srcsize bytes will be written (${listed#* })"
  counts+=("$bytes")
  total=$((total + bytes))
  n=$((n + 1))
done <<< "$pairs"

written=0 n=0
progress "write 0 $total"
while IFS=' ' read -r src dst boot; do
  [ -n "$src" ] || continue
  srcsize=$(size "$src")
  "$reader" classic-copy "$devdir/$src" "$devdir/$dst" "$boot" "$state/classic.extents.$n" "$state/classic.progress" "$written" "$total"
  rc=$?
  case "$rc" in
    0) ;;
    5) echo "the source $src cannot be read"; finish 5 ;;
    *) echo "could not write $src onto $dst (exit $rc)"; finish 6 ;;
  esac
  # the target may be larger than the disk: what lies after the disk is cleared before anything reads it
  cleared=$(clear_tail "$devdir/$dst" "$srcsize") || { echo "could not clear what lies after the disk on $dst"; finish 6; }
  written=$((written + counts[n]))
  echo "$dst $srcsize" >> "$state/classic.disks"
  echo "$dst ${cleared#cleared }" >> "$state/classic.cleared"
  progress "write $written $total"
  n=$((n + 1))
done <<< "$pairs"
sync
progress "done $written $total"
finish 0
RUN
CL_STATE="$state" CL_DEV_DIR="$devdir" READER="${READER:-}" setsid nohup bash "$state/classic-run.sh" > /dev/null 2>&1 < /dev/null &
echo $! > "$state/classic.pid"
echo started
