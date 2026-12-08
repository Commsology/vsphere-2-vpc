set -uo pipefail
# Stops a fetch that is still running and removes its files. It is safe to run again. CL_STATE and CL_SECRETS are for the tests.
state=${CL_STATE:-/scratch}
pid=$(cat "$state/classic.pid" 2> /dev/null || true)
case "$pid" in '' | *[!0-9]*) pid= ;; esac
if [ -n "$pid" ] && kill -0 "$pid" 2> /dev/null; then
  kill -TERM -- "-$pid" 2> /dev/null || kill -TERM "$pid" 2> /dev/null || true
  for _ in $(seq 1 30); do kill -0 "$pid" 2> /dev/null || break; sleep 1; done
  kill -KILL -- "-$pid" 2> /dev/null || true
fi
# an image fetch (way I) also leaves a token file in a memory-backed folder and the downloaded disk on the scratch volume
rm -f "$state"/classic.extents.* "$state/classic.pairs" "$state/classic-image.vhd" "${CL_SECRETS:-/run/v2v-classic}/auth"
