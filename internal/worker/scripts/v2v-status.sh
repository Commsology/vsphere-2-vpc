# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/v2v-status.sh; changed: also prints virt-v2v's no-virtio-drivers line, as inplace-status.sh does (D16).
if [ -f /scratch/v2v.exit ]; then echo "exit $(cat /scratch/v2v.exit)"; else echo running; fi
grep -a -E '^virt-v2v: |^\[ *[0-9.]+\] [A-Z]' /scratch/v2v.log 2>/dev/null | tail -n 6 || true
# virt-v2v exits 0 when it installed no virtio drivers, so report that line too (D16)
grep -a 'does not have virtio drivers installed' /scratch/v2v.log 2>/dev/null | tail -n 1 || true
