set -uo pipefail
# Stops a fetch that is still running and removes everything it put on the worker: the downloaded OVA, the extracted
# disks and the folder that holds the address. It is safe to run again. The scratch volume itself goes with the worker.
# OVA_STATE, OVA_SECRETS and OVA_SCRATCH are for the tests.
state=${OVA_STATE:-/scratch}
secrets=${OVA_SECRETS:-/run/v2v-ova}
scratch=${OVA_SCRATCH:-/mnt/v2v-scratch}
pid=$(cat "$state/ova.pid" 2> /dev/null || true)
case "$pid" in '' | *[!0-9]*) pid= ;; esac
if [ -n "$pid" ] && kill -0 "$pid" 2> /dev/null; then
  kill -TERM -- "-$pid" 2> /dev/null || kill -TERM "$pid" 2> /dev/null || true
  for _ in $(seq 1 30); do kill -0 "$pid" 2> /dev/null || break; sleep 1; done
  kill -KILL -- "-$pid" 2> /dev/null || true
fi
rm -rf "$secrets" "$scratch/ova.tar" "$scratch/disks"
