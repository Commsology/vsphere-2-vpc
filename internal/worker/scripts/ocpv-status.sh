set -uo pipefail
# The first line is "running" or "exit <code>". Then "progress <phase> <bytes> <total>", one "disk <device> <bytes>" for each
# disk written, one "cleared <device> <bytes>" for each disk whose volume had what lay after it zeroed, and the last lines of the log, each starting "log ". A fetch with no exit file whose process is gone
# died without finishing: exit 8. OCPV_STATE is for the tests.
state=${OCPV_STATE:-/scratch}
if [ -f "$state/ocpv.exit" ]; then
  echo "exit $(cat "$state/ocpv.exit")"
else
  pid=$(cat "$state/ocpv.pid" 2> /dev/null || true)
  case "$pid" in '' | *[!0-9]*) pid= ;; esac
  if [ -n "$pid" ] && kill -0 "$pid" 2> /dev/null; then echo running; else echo "exit 8"; fi
fi
if [ -f "$state/ocpv.progress" ]; then echo "progress $(cat "$state/ocpv.progress")"; fi
if [ -f "$state/ocpv.disks" ]; then
  while read -r dev bytes; do echo "disk $dev $bytes"; done < "$state/ocpv.disks"
fi
if [ -f "$state/ocpv.cleared" ]; then
  while read -r dev bytes; do echo "cleared $dev $bytes"; done < "$state/ocpv.cleared"
fi
tail -n 8 "$state/ocpv.log" 2> /dev/null | sed 's/^/log /' || true
