# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/windows-overlays.sh; changed: none.
set -euo pipefail
# DEVS is a list of presented device paths. The backup disks are read-only, so each gets a copy-on-write
# qcow2 overlay in /scratch, and the NTFS "not cleanly unmounted" flag is cleared on the overlay
# (P-04 source 2, P-03c, P-08). virt-v2v then reads the overlays. Prints one overlay path per device, in order.
modprobe nbd max_part=16
mkdir -p /scratch
connected=()
disconnect_all() {
  for nbd in "${connected[@]}"; do qemu-nbd -d "$nbd" > /dev/null 2>&1 || true; done
}
trap disconnect_all EXIT
n=0
for d in $DEVS; do
  overlay="/scratch/vvr-overlay-$(basename "$d").qcow2"
  nbd="/dev/nbd$n"
  rm -f "$overlay"
  qemu-img create -f qcow2 -b "$d" -F raw "$overlay" > /dev/null
  qemu-nbd --connect="$nbd" --format=qcow2 "$overlay"
  connected+=("$nbd")
  udevadm settle
  partprobe "$nbd" || true
  udevadm settle
  for part in "$nbd"p*; do
    [ -b "$part" ] || continue
    if [ "$(blkid -o value -s TYPE "$part" 2> /dev/null || true)" = ntfs ]; then
      ntfsfix -d "$part" >&2
    fi
  done
  qemu-nbd -d "$nbd" > /dev/null
  echo "$overlay"
  n=$((n + 1))
done
