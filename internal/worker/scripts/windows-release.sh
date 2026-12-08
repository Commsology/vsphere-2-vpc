# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/windows-release.sh; changed: none.
set -euo pipefail
# Leaves no overlay behind. Safe to run again: it disconnects whatever is still attached to an nbd
# device and removes the overlay files.
for nbd in /dev/nbd[0-9]*; do
  [ -b "$nbd" ] || continue
  case "$nbd" in *p*) continue ;; esac
  qemu-nbd -d "$nbd" > /dev/null 2>&1 || true
done
rm -f /scratch/vvr-overlay-*.qcow2
