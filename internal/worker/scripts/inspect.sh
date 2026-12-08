# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/inspect.sh; changed: none.
# DEVS is the presented disks, as device paths. virt-inspector only reads; nothing is mounted read-write or written.
export LIBGUESTFS_BACKEND=direct
set --
for d in $DEVS; do set -- "$@" -a "$d"; done
# KEY_ARGS is empty or --key options naming files in /run/v2v-keys (no key value); it is split on spaces on purpose.
# shellcheck disable=SC2086
virt-inspector --format=raw $KEY_ARGS "$@"
