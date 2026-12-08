# Shared by the fetch scripts (classic-fetch.sh, ova-fetch.sh, hyperv-fetch.sh, ocpv-fetch.sh): the control side puts this text
# in front of them. A new volume can hold what an earlier user of its storage left, such as a backup GPT header in its last
# sector, and libguestfs reads that in preference to the disk that was written. clear_tail DEVICE WRITTEN zeroes what lies
# after the WRITTEN bytes of DEVICE, never a written byte, and prints "cleared <bytes>". When the gap to the end of the
# volume is at most 2 GiB, all of it is zeroed; when it is larger, the first MiB of it and the last MiB of the volume.
# The size of the volume is read from the device (blockdev --getsize64), never taken from the plan.

# zero_range DEVICE OFFSET LENGTH writes zeros over the bytes, whatever the alignment of OFFSET: the bytes before the next
# 4096-byte boundary, then whole blocks, then what is left.
zero_range() {
  local dev=$1 off=$2 len=$3 lead blocks
  lead=$(((4096 - off % 4096) % 4096))
  if [ "$lead" -gt "$len" ]; then lead=$len; fi
  if [ "$lead" -gt 0 ]; then
    dd if=/dev/zero of="$dev" bs=1 seek="$off" count="$lead" conv=notrunc 2> /dev/null || return 1
    off=$((off + lead))
    len=$((len - lead))
  fi
  blocks=$((len / 4096))
  if [ "$blocks" -gt 0 ]; then
    dd if=/dev/zero of="$dev" bs=4096 seek=$((off / 4096)) count="$blocks" conv=notrunc 2> /dev/null || return 1
    off=$((off + blocks * 4096))
    len=$((len - blocks * 4096))
  fi
  if [ "$len" -gt 0 ]; then
    dd if=/dev/zero of="$dev" bs=1 seek="$off" count="$len" conv=notrunc 2> /dev/null || return 1
  fi
}

clear_tail() {
  local dev=$1 written=$2 size gap first=1048576 limit=2147483648 tail_at
  case "$written" in '' | *[!0-9]*) echo "clear_tail: no written size for $dev" >&2; return 1 ;; esac
  # a written size of 0 would make the whole volume "after the written bytes"
  if [ "$written" -le 0 ]; then echo "clear_tail: the written size of $dev is 0" >&2; return 1; fi
  size=$(blockdev --getsize64 "$dev" 2> /dev/null) || size=0
  case "$size" in '' | *[!0-9]*) size=0 ;; esac
  if [ "$size" -le 0 ]; then echo "clear_tail: the size of $dev cannot be read" >&2; return 1; fi
  if [ "$written" -gt "$size" ]; then echo "clear_tail: $written written bytes do not fit $dev ($size bytes)" >&2; return 1; fi
  gap=$((size - written))
  if [ "$gap" -le "$limit" ]; then
    zero_range "$dev" "$written" "$gap" || return 1
    echo "cleared $gap"
    return 0
  fi
  tail_at=$((size - first))
  zero_range "$dev" "$written" "$first" || return 1
  zero_range "$dev" "$tail_at" "$first" || return 1
  echo "cleared $((2 * first))"
}
