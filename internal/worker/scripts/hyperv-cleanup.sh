set -uo pipefail
# Stops a fetch that is still running and removes everything it put on the worker: the credentials file, and the mount of
# the share, and, for a Kerberos fetch, the ticket (kdestroy) and the host name pin of /etc/hosts. It is safe to run again.
# HV_STATE, HV_SECRETS, HV_MOUNT, HV_HOSTS and HV_KRBCC_DIR are for the tests.
state=${HV_STATE:-/scratch}
secrets=${HV_SECRETS:-/run/v2v-hyperv}
mnt=${HV_MOUNT:-/mnt/v2v-hyperv}
hostsfile=${HV_HOSTS:-/etc/hosts}
krbcc=${HV_KRBCC_DIR:-/run/v2v-hyperv-krb}
pid=$(cat "$state/hyperv.pid" 2> /dev/null || true)
case "$pid" in '' | *[!0-9]*) pid= ;; esac
if [ -n "$pid" ] && kill -0 "$pid" 2> /dev/null; then
  kill -TERM -- "-$pid" 2> /dev/null || kill -TERM "$pid" 2> /dev/null || true
  for _ in $(seq 1 30); do kill -0 "$pid" 2> /dev/null || break; sleep 1; done
  kill -KILL -- "-$pid" 2> /dev/null || true
fi
rm -rf "$secrets"
if [ -d "$krbcc" ]; then
  kdestroy > /dev/null 2>&1 || true
  rm -rf "$krbcc"
fi
if [ -f "$hostsfile" ] && grep -q -- '# v2v-hyperv' "$hostsfile" 2> /dev/null; then
  grep -v -- '# v2v-hyperv' "$hostsfile" > "$hostsfile.v2v-tmp" 2> /dev/null || true
  cat "$hostsfile.v2v-tmp" > "$hostsfile" 2> /dev/null || true
  rm -f "$hostsfile.v2v-tmp"
fi
# the mount point is removed only once nothing is mounted on it: a recursive delete of a mounted share would reach the host's files
if findmnt -n "$mnt" > /dev/null 2>&1; then
  umount "$mnt" 2> /dev/null || umount -l "$mnt" 2> /dev/null || true
fi
if ! findmnt -n "$mnt" > /dev/null 2>&1; then rmdir "$mnt" 2> /dev/null || true; fi
rm -f "$state/hyperv.disklist"
