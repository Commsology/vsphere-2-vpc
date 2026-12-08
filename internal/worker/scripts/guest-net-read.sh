set -euo pipefail
# BOOT_DEV is the converted boot volume, SELECT_SCRIPT the content of guest-net-select.sh, PROBES the guest
# paths, separated by spaces, to check for a symbolic link (cloud-init's systemd units enabled), and MASKS the
# paths whose link to /dev/null masks a unit. The volume is opened read-only, in one libguestfs launch. The output is read by ReadGuestNet. The guest's disk is not trusted.
# The copy of /etc holds shadow and the SSH host keys, so it is removed when the script ends, on error too.
# ROOT is the guest's chosen root, or empty when the guest has one root.
ROOT="${ROOT:-}"
# mount_cmds prints the guestfish commands that attach the guest's chosen root read-only at /. libguestfs's own
# inspection (guestfish -i) stops on a guest with more than one root, such as a SUSE guest with btrfs snapshots; the
# chosen root is a device, or btrfsvol:<device>/<subvolume>.
mount_cmds() {
  if [[ $ROOT =~ ^btrfsvol:(/dev/[^/]+)/(.+)$ ]]; then
    echo "mount-vfs ro,subvol=${BASH_REMATCH[2]} btrfs ${BASH_REMATCH[1]} /"
  else
    echo "mount-ro $ROOT /"
  fi
}
clean() { rm -rf /scratch/v2v-etc /scratch/v2v-etc.tar /scratch/v2v-select.sh; }
clean
trap clean EXIT
mkdir -p /scratch/v2v-etc
printf '%s\n' "$SELECT_SCRIPT" > /scratch/v2v-select.sh
# The links are checked in the guest, before the copy below loses them. is-file and is-symlink print one line,
# true or false, and say false for a path that does not exist.
n=1
cmds=$'tar-out /etc /scratch/v2v-etc.tar\nis-file /usr/bin/cloud-init'
gf=(-i)
if [ -n "$ROOT" ]; then
  gf=()
  cmds="run"$'\n'"$(mount_cmds)"$'\n'"$cmds"
fi
for p in $PROBES; do
  cmds+=$'\n'"is-symlink $p"
  n=$((n + 1))
done
facts=$(printf '%s\n' "$cmds" | LIBGUESTFS_BACKEND=direct guestfish --ro $KEY_ARGS -a "$BOOT_DEV" "${gf[@]}" | tail -n "$n")
tar -xf /scratch/v2v-etc.tar -C /scratch/v2v-etc --no-same-owner
# A name with a newline or another control character would be split when a script reads a file list.
find /scratch/v2v-etc -name '*[[:cntrl:]]*' -prune -exec rm -rf {} +
# A mask is a link to /dev/null. readlink reads the link's text and does not follow it.
for p in $MASKS; do
  c=/scratch/v2v-etc/${p#/etc/}
  if [ -L "$c" ] && [ "$(readlink "$c")" = /dev/null ]; then
    echo "masked $p"
  fi
done
# A link in the guest must never be followed on the worker.
find /scratch/v2v-etc -type l -delete
{
  read -r v
  echo "cloud-init $(printf '%s' "$v" | tr -d '[:space:]')"
  for p in $PROBES; do
    read -r v
    echo "link $p $(printf '%s' "$v" | tr -d '[:space:]')"
  done
} <<< "$facts"
ETC=/scratch/v2v-etc sh /scratch/v2v-select.sh
