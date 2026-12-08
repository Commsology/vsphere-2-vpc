set -uo pipefail
# Stops a fetch that is still running and removes what it put on the worker: the export's token file and certificate. It
# is safe to run again. OCPV_STATE and OCPV_SECRETS are for the tests.
state=${OCPV_STATE:-/scratch}
secrets=${OCPV_SECRETS:-/run/v2v-ocpv}
pid=$(cat "$state/ocpv.pid" 2> /dev/null || true)
case "$pid" in '' | *[!0-9]*) pid= ;; esac
if [ -n "$pid" ] && kill -0 "$pid" 2> /dev/null; then
  kill -TERM -- "-$pid" 2> /dev/null || kill -TERM "$pid" 2> /dev/null || true
  for _ in $(seq 1 30); do kill -0 "$pid" 2> /dev/null || break; sleep 1; done
  kill -KILL -- "-$pid" 2> /dev/null || true
fi
rm -rf "$secrets"
