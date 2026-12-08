# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/identity-write.sh; changed: none.
set -euo pipefail
# WRITES holds one line per volume, decided by ResolveIdentity:
#   gpt|<device>|<disk guid or empty>|<partition>=<guid> <partition>=<guid> ...
#   mbr|<device>|<0x disk signature>|
# Partition GUIDs are written first, then the disk GUID, as in P-08.
while IFS='|' read -r kind dev id parts; do
  [ -n "$kind" ] || continue
  case "$kind" in
    gpt)
      for p in $parts; do sgdisk -u "${p%%=*}:${p#*=}" "$dev"; done
      if [ -n "$id" ]; then sgdisk -U "$id" "$dev"; fi
      ;;
    mbr)
      sfdisk --disk-id "$dev" "$id"
      ;;
    *)
      echo "unknown identity line: $kind" >&2
      exit 1
      ;;
  esac
  partprobe "$dev" || true
done <<< "$WRITES"
udevadm settle
sync
