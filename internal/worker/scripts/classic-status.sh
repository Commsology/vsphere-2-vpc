set -uo pipefail
# The first line is "running" or "exit <code>". Then "progress <phase> <bytes> <total>", one "disk <device> <bytes>" for each
# disk written, one "cleared <device> <bytes>" for each disk whose volume had what lay after it zeroed, one "report <json>"
# for each disk listed (v2v-reader's report: the used-block list or why the disk is read whole, and after the copy the bytes and
# seconds it took; no secret is in it), and the last lines of the log, each starting "log ". A fetch with no exit file whose process is gone
# died without finishing: exit 8. CL_STATE is for the tests.
state=${CL_STATE:-/scratch}
if [ -f "$state/classic.exit" ]; then
  echo "exit $(cat "$state/classic.exit")"
else
  pid=$(cat "$state/classic.pid" 2> /dev/null || true)
  case "$pid" in '' | *[!0-9]*) pid= ;; esac
  if [ -n "$pid" ] && kill -0 "$pid" 2> /dev/null; then echo running; else echo "exit 8"; fi
fi
if [ -f "$state/classic.progress" ]; then echo "progress $(cat "$state/classic.progress")"; fi
if [ -f "$state/classic.disks" ]; then
  while read -r dev bytes; do echo "disk $dev $bytes"; done < "$state/classic.disks"
fi
if [ -f "$state/classic.cleared" ]; then
  while read -r dev bytes; do echo "cleared $dev $bytes"; done < "$state/classic.cleared"
fi
n=0
while [ -f "$state/classic.extents.$n.report" ]; do
  echo "report $(cat "$state/classic.extents.$n.report")"
  n=$((n + 1))
done
tail -n 8 "$state/classic.log" 2> /dev/null | sed 's/^/log /' || true
