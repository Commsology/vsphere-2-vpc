set -euo pipefail
# Standard input holds one line per key, "KEY <n> <base64 of the value>". The values never appear in this script, a
# command line or an environment variable. V2V_KEY_DIR is for the tests, which run this script off the worker.
umask 077
dir="${V2V_KEY_DIR:-/run/v2v-keys}"
# /run is memory-backed on the worker image; if it is not, a key would reach a disk, so nothing is written.
fstype=$(findmnt -n -o FSTYPE /run)
if [ "$fstype" != tmpfs ]; then
  echo "/run is not a tmpfs on this worker (it is '$fstype'), so the disk keys are not written" >&2
  exit 1
fi
finished=
trap 'if [ -z "$finished" ]; then rm -rf "$dir"; fi' EXIT
rm -rf "$dir"
mkdir -m 0700 "$dir"
while read -r tag n b64; do
  [ "$tag" = KEY ] || { echo "unexpected input" >&2; exit 1; }
  case "$n" in '' | *[!0-9]*) echo "unexpected key number" >&2; exit 1 ;; esac
  printf '%s' "$b64" | base64 -d > "$dir/$n"
  chmod 0600 "$dir/$n"
done
finished=1
