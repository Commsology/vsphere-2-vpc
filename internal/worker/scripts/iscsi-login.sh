# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/iscsi-login.sh; changed: none.
set -euo pipefail
# PORTAL, PORT and MOUNT_ID come from the VBR publish. Each publish has its own port and its own
# target, whose name ends with the mount id without dashes (P-03).
SUFFIX=$(printf '%s' "$MOUNT_ID" | tr -d '-')
systemctl enable --now iscsid >/dev/null 2>&1 || true
iscsiadm -m discovery -t sendtargets -p "$PORTAL:$PORT" > /tmp/vvr-discovery.txt
TARGET=$(awk -v s="$SUFFIX" 'index($2, s) { print $2 }' /tmp/vvr-discovery.txt | head -1)
if [ -z "$TARGET" ]; then
  echo "no iSCSI target for mount $MOUNT_ID on port $PORT; the portal offered:" >&2
  cat /tmp/vvr-discovery.txt >&2
  exit 1
fi
iscsiadm -m node -T "$TARGET" -p "$PORTAL:$PORT" --login
sleep 4
for t in /sys/block/sd*/device/timeout; do echo 900 > "$t"; done
udevadm settle
