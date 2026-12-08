# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/v2v-start.sh; changed: none.
set -euo pipefail
# NAME, DOMAIN_XML, LINKS and V2V_OPTS come from the engine. V2V_OPTS is empty for Linux and holds the Windows options otherwise. LINKS is "<file>=<device> ..." where each file is
# what virt-v2v names an output disk and each device is the attached target volume it must write to (P-03).
mkdir -p /scratch /out
chmod 666 /dev/kvm 2>/dev/null || true
rm -rf "/out/$NAME" /scratch/v2v.exit /scratch/v2v.log
mkdir -p "/out/$NAME"
printf '%s\n' "$DOMAIN_XML" > "/scratch/$NAME.xml"
for l in $LINKS; do ln -sfn "${l#*=}" "/out/$NAME/${l%%=*}"; done
cat > /scratch/v2v-run.sh <<RUN
export LIBGUESTFS_BACKEND=direct VIRT_V2V_TMPDIR=/scratch
virt-v2v -v -x $V2V_OPTS $KEY_ARGS -i libvirtxml /scratch/$NAME.xml -o disk -os /out/$NAME -of raw > /scratch/v2v.log 2>&1
echo \$? > /scratch/v2v.exit
RUN
# sample the disks (the target volumes and the presented iSCSI disks) and the CPU every 5 s until virt-v2v exits; the engine
# saves /scratch/io.log with the record, so a timing run shows what limited the copy (issue 75)
cat > /scratch/io-sample.sh <<'SAMPLE'
: > /scratch/io.log
while [ ! -f /scratch/v2v.exit ]; do
  # iostat and top print averages since boot in their first report, so each takes two reports and keeps the second,
  # which covers only the last few seconds
  { echo "=== $(date -u +%Y-%m-%dT%H:%M:%SZ)"; iostat -dxk 4 2 | awk '/^Device/{n++} n==2'; top -b -n 2 -d 2 | awk '/^top -/{n++} n==2' | head -n 15; } >> /scratch/io.log 2>&1
  sleep 1
done
SAMPLE
setsid nohup bash /scratch/io-sample.sh > /dev/null 2>&1 < /dev/null &
# run detached so a dropped SSH connection does not stop a copy that takes an hour
setsid nohup bash /scratch/v2v-run.sh > /dev/null 2>&1 < /dev/null &
echo started
