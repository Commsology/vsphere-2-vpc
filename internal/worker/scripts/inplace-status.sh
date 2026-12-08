set -euo pipefail
if [ -f /scratch/inplace.exit ]; then echo "exit $(cat /scratch/inplace.exit)"; else echo running; fi
grep -a -E '^virt-v2v: |^\[ *[0-9.]+\] [A-Z]' /scratch/inplace.log 2>/dev/null | tail -n 6 || true
# the dirty-NTFS message can scroll out of the tail, so repeat it when the log holds it
grep -a 'not cleanly unmounted' /scratch/inplace.log 2>/dev/null | tail -n 1 || true
# virt-v2v exits 0 when it installed no virtio drivers, so report that line too (P-10.3b)
grep -a 'does not have virtio drivers installed' /scratch/inplace.log 2>/dev/null | tail -n 1 || true
# the failure's cause: virt-v2v-in-place's error lines and libguestfs' "Original error:" line, which carries the message of
# the tool that failed (for BitLocker, cryptsetup's); kernel lines in the log would otherwise push them out of the tail
grep -a -E '^(virt-v2v(-in-place)?: (error|could not)|Original error:|libguestfs: error)' /scratch/inplace.log 2>/dev/null | tail -n 4 || true
