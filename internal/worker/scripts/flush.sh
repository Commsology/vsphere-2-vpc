# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/flush.sh; changed: none.
set -euo pipefail
sync
for d in $DEVS; do blockdev --flushbufs "$d"; done
