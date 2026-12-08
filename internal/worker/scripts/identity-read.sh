# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/identity-read.sh; changed: none.
set -euo pipefail
# DEVS is the list of written volumes, boot volume first. Nothing is written to them: partitions are mounted
# read-only. The output is read by ParseIdentityDump: sections that start with a line "@@ <name>".
work=/scratch/identity
mounted=()
cleanup() {
  for m in "${mounted[@]}"; do umount "$m" > /dev/null 2>&1 || true; done
}
trap cleanup EXIT
rm -rf "$work"
mkdir -p "$work"

for d in $DEVS; do
  echo "@@ disk $d"
  sfdisk --json "$d"
done

boot=${DEVS%% *}
partprobe "$boot" || true
udevadm settle
bcdpart=0
ospart=0
for part in $(lsblk -ln -o NAME,TYPE "$boot" | awk '$2 == "part" { print "/dev/" $1 }'); do
  n=$(cat "/sys/class/block/$(basename "$part")/partition")
  mnt="$work/mnt$n"
  mkdir -p "$mnt"
  mount -o ro "$part" "$mnt" 2> /dev/null || continue
  mounted+=("$mnt")
  if [ "$bcdpart" = 0 ]; then
    f=$(find "$mnt" -maxdepth 4 \( -ipath "$mnt/efi/microsoft/boot/bcd" -o -ipath "$mnt/boot/bcd" \) -type f -print -quit 2>> "$work/find.err" || true)
    if [ -n "$f" ]; then
      cp "$f" "$work/BCD"
      bcdpart=$n
    fi
  fi
  if [ "$ospart" = 0 ]; then
    f=$(find "$mnt" -maxdepth 5 -ipath "$mnt/windows/system32/config/system" -type f -print -quit 2>> "$work/find.err" || true)
    if [ -n "$f" ]; then
      cp "$f" "$work/SYSTEM"
      ospart=$n
    fi
  fi
done

# find exits 1 on an unreadable folder. That only matters when it stopped the search finding the identity.
if [ -s "$work/find.err" ] && { [ "$bcdpart" = 0 ] || [ "$ospart" = 0 ]; }; then
  cat "$work/find.err" >&2
  exit 1
fi

echo "@@ parts bcd=$bcdpart os=$ospart"
if [ -s "$work/BCD" ]; then
  echo "@@ bcd"
  hivexregedit --export "$work/BCD" '\Objects'
fi
if [ -s "$work/SYSTEM" ]; then
  echo "@@ system"
  hivexregedit --export "$work/SYSTEM" '\MountedDevices'
fi
echo "@@ end"
