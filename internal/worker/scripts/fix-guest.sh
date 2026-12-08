# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/fix-guest.sh; changed: NET_TAR and NET_REMOVE write and
# remove network files in the same virt-customize call, before guest-fix.sh runs; the serial console result is read back with virt-cat, and a guest where that step changed something is relabelled.
set -euo pipefail
KEY_ARGS="${KEY_ARGS:-}"
# BOOT_DEV is the written boot volume and FIX_SCRIPT the content of guest-fix.sh.
# RESET_REGISTRATION is sles or empty (spec 5.7).
# NET_TAR (base64 of a gzip tar of files at their guest paths: the rewritten network files and the backups of the
# originals) and NET_REMOVE (guest paths, one per line) may be empty. virt-customize applies its options in
# command line order, so these come first and guest-fix.sh still turns a static file into DHCP afterwards.
printf '%s\n' "$FIX_SCRIPT" > /tmp/vvr-guest-fix.sh
args=(-a "$BOOT_DEV")
# KEY_ARGS is empty or --key options naming files in /run/v2v-keys (no key value). The tools are given it split on spaces
# on purpose.
read -ra keyargs <<< "${KEY_ARGS:-}"
args+=("${keyargs[@]}")
# ROOT is the guest's chosen root, or empty. virt-customize has no option to choose a root, and stops on a guest with more
# than one (a SUSE guest with btrfs snapshots). With a chosen root the same operations run through guestfish, with that
# root and the guest's other file systems mounted by hand. Each operation is recorded for both paths by the functions below.
ROOT="${ROOT:-}"
US=$'\x1f'
ops=()
add_mkdir() { args+=(--mkdir "$1"); ops+=("mkdir-p$US$1"); }
add_upload() { args+=(--upload "$1:$2"); ops+=("upload$US$1$US$2"); }
add_chmod() { args+=(--chmod "$1:$2"); ops+=("chmod$US$1$US$2"); }
add_delete() { args+=(--delete "$1"); ops+=("rm-rf$US$1"); }
add_run() { args+=(--run-command "$1"); ops+=("sh$US$1"); }
add_relabel() { args+=(--selinux-relabel); ops+=("relabel"); }
# V2V_NET_DIR is for the tests, which run this script off the worker.
net_dir="${V2V_NET_DIR:-/scratch/v2v-net}"
if [ -n "${NET_TAR:-}" ]; then
  rm -rf "$net_dir"
  mkdir -p "$net_dir"
  printf '%s' "$NET_TAR" | base64 -d | tar -xzpf - -C "$net_dir"
  # One upload per file. Copying a tree in would also set the modes of guest folders that exist already, such as
  # /etc/NetworkManager/system-connections (0700). --mkdir makes a missing folder and leaves an existing one alone.
  # The backups go first, so a failed rewrite never leaves a changed file without its original.
  files=$(cd "$net_dir" && { if [ -d var ]; then find var -type f | sort; fi; if [ -d etc ]; then find etc -type f | sort; fi; } | sed 's|^|/|')
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    dirname "$f"
  done <<< "$files" | sort -u > "$net_dir.dirs"
  while IFS= read -r d; do
    add_mkdir "$d"
  done < "$net_dir.dirs"
  rm -f "$net_dir.dirs"
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    add_upload "$net_dir$f" "$f"
  done <<< "$files"
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    mode=$(ls -ld "$net_dir$f" | cut -c2-10 | awk '{
      n = 0
      for (i = 0; i < 3; i++) {
        v = 0
        if (substr($0, i * 3 + 1, 1) == "r") v += 4
        if (substr($0, i * 3 + 2, 1) == "w") v += 2
        if (substr($0, i * 3 + 3, 1) ~ /[xst]/) v += 1
        n = n * 8 + v
      }
      printf "0%o", n
    }')
    add_chmod "$mode" "$f"
  done <<< "$files"
fi
if [ -n "${NET_REMOVE:-}" ]; then
  while IFS= read -r p; do
    [ -n "$p" ] || continue
    add_delete "$p"
  done <<< "$NET_REMOVE"
fi
# DRIVER_FILES (bare metal only, spec 3.7) names the network card driver packages in DRIVER_DIR, the worker's cache, one
# per line. They are uploaded and bm-driver-install.sh (DRIVER_SCRIPT) installs them before guest-fix.sh runs, so the LUKS
# step of guest-fix.sh, which rebuilds every initramfs, still comes last. A package missing from the cache (a worker
# replaced after the fetch) stops the fix here: nothing is fetched after switchover. V2V_DRIVER_DIR is for the tests.
if [ -n "${DRIVER_FILES:-}" ]; then
  driver_dir="${V2V_DRIVER_DIR:-$DRIVER_DIR}"
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    if [ ! -f "$driver_dir/$f" ]; then
      echo "VVR_BM_DRIVER=failed:$f is not in the worker's package cache, so the driver cannot be installed"
      exit 0
    fi
  done <<< "$DRIVER_FILES"
  printf '%s\n' "$DRIVER_SCRIPT" > /tmp/vvr-bm-driver.sh
  add_mkdir /var/cache/v2v-bm-driver
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    add_upload "$driver_dir/$f" "/var/cache/v2v-bm-driver/$f"
  done <<< "$DRIVER_FILES"
  add_upload /tmp/vvr-bm-driver.sh /tmp/vvr-bm-driver.sh
  add_run "DRIVER_KERNEL='$DRIVER_KERNEL' DRIVER_MODE='$DRIVER_MODE' sh /tmp/vvr-bm-driver.sh"
  add_delete /tmp/vvr-bm-driver.sh
fi
add_upload /tmp/vvr-guest-fix.sh /tmp/vvr-guest-fix.sh
# BARE_METAL is set to 1 for a bare metal target (spec 3.7) and empty otherwise; a virtual server move's command is unchanged.
# A bare metal move's fixes run with no network in the appliance: the driver packages come from the worker's cache only.
bm_env=
if [ -n "${BARE_METAL:-}" ]; then
  bm_env="BARE_METAL=1 "
  args+=(--no-network)
fi
add_run "${bm_env}RESET_REGISTRATION='$RESET_REGISTRATION' sh /tmp/vvr-guest-fix.sh"
add_delete /tmp/vvr-guest-fix.sh
# A relabel walks the whole root file system, so it is asked for only when network files were written or removed.
relabelled=
if [ -n "${NET_TAR:-}" ] || [ -n "${NET_REMOVE:-}" ] || [ -n "${BARE_METAL:-}" ]; then
  add_relabel
  relabelled=yes
fi
if [ -n "$ROOT" ]; then
  # One guestfish session in remote-control mode: the shell reads the guest's mount points between commands.
  export LIBGUESTFS_BACKEND=direct
  eval "$(guestfish --listen $KEY_ARGS -a "$BOOT_DEV")"
  gf() { guestfish --remote -- "$@"; }
  stop_gf() { guestfish --remote -- exit > /dev/null 2>&1 || true; }
  trap stop_gf EXIT
  gf run
  gf inspect-os > /dev/null
  # the chosen root first, then the other file systems (/boot, /boot/efi, /var and so on) by the length of their mount point
  gf mount "$ROOT" /
  # The list is read into an array first, and / is skipped by an if: no pipeline's last status can leak out under pipefail.
  mounts=()
  while IFS= read -r line; do mounts+=("$line"); done < <(gf inspect-get-mountpoints "$ROOT")
  sortable=()
  for line in "${mounts[@]+"${mounts[@]}"}"; do
    mp=${line%%: *}
    dev=${line#*: }
    if [ -n "$mp" ] && [ "$mp" != / ] && [ -n "$dev" ]; then
      sortable+=("${#mp} $mp $dev")
    fi
  done
  ordered=()
  if [ "${#sortable[@]}" -gt 0 ]; then
    while IFS= read -r line; do ordered+=("$line"); done < <(printf '%s\n' "${sortable[@]}" | sort -n)
  fi
  for entry in "${ordered[@]+"${ordered[@]}"}"; do
    read -r _ mp dev <<< "$entry"
    gf mkdir-p "$mp" || true
    gf mount "$dev" "$mp" || echo "VVR_MOUNT_SKIPPED=$mp" >&2
  done
  relabel() { gf -selinux-relabel /etc/selinux/targeted/contexts/files/file_contexts / || true; }
  for op in "${ops[@]}"; do
    IFS="$US" read -r kind a b <<< "$op"
    case $kind in
      mkdir-p) gf mkdir-p "$a" ;;
      upload) gf upload "$a" "$b" ;;
      chmod) gf chmod "$a" "$b" ;;
      rm-rf) gf rm-rf "$a" ;;
      sh) gf sh "$a" ;;
      relabel) relabel ;;
    esac
  done
  if res=$(gf cat /var/lib/v2v/serial-console.result 2>/dev/null) && [ -n "$res" ]; then
    printf '%s\n' "$res"
    if [ "$res" = "VVR_SERIAL_CONSOLE=enabled" ] && [ -z "$relabelled" ]; then
      relabel
    fi
  else
    echo "VVR_SERIAL_CONSOLE=failed:the result could not be read back from the guest"
  fi
  # the LUKS initramfs step (guest-fix.sh step 6) leaves its own result; a guest without LUKS leaves none
  if luks=$(gf cat /var/lib/v2v/luks-initramfs.result 2>/dev/null) && [ -n "$luks" ]; then printf '%s\n' "$luks"; fi
  # the bare metal fixes (guest-fix.sh step 7) leave their own result
  if [ -n "${BARE_METAL:-}" ] && bm=$(gf cat /var/lib/v2v/bm-fix.result 2>/dev/null) && [ -n "$bm" ]; then printf '%s\n' "$bm"; fi
  if [ -n "${DRIVER_FILES:-}" ] && drv=$(gf cat /var/lib/v2v/bm-driver.result 2>/dev/null) && [ -n "$drv" ]; then printf '%s\n' "$drv"; fi
  gf umount-all
  exit 0
fi
LIBGUESTFS_BACKEND=direct virt-customize "${args[@]}"
# virt-customize does not print what a command prints, so guest-fix.sh leaves its serial console result in a file in
# the guest. It is left there: /var/lib/v2v/serial-console.result is one line the guest can ignore.
read_result() {
  LIBGUESTFS_BACKEND=direct virt-cat $KEY_ARGS -a "$BOOT_DEV" /var/lib/v2v/serial-console.result 2>/dev/null
}
if res=$(read_result) && [ -n "$res" ]; then
  printf '%s\n' "$res"
  # The serial step wrote the boot loader files and a getty link, and left its result file; on an SELinux guest they
  # need labels. The step is only known to have changed something now, so this is a second, relabel-only call. A guest
  # without SELinux ignores the option, and a guest where nothing changed is not relabelled.
  if [ "$res" = "VVR_SERIAL_CONSOLE=enabled" ] && [ -z "$relabelled" ]; then
    # The move must not fail on this: the guest is already fixed, and an enforcing guest may only need a relabel.
    if ! LIBGUESTFS_BACKEND=direct virt-customize $KEY_ARGS -a "$BOOT_DEV" --selinux-relabel; then
      echo "VVR_RELABEL=failed"
    fi
  fi
else
  echo "VVR_SERIAL_CONSOLE=failed:the result could not be read back from the guest"
fi
# The LUKS initramfs step (guest-fix.sh step 6) leaves its own result file when the guest has a crypttab; it is printed
# so that the worker can fail the move on VVR_LUKS_INITRAMFS=failed:...
if luks=$(LIBGUESTFS_BACKEND=direct virt-cat $KEY_ARGS -a "$BOOT_DEV" /var/lib/v2v/luks-initramfs.result 2>/dev/null) && [ -n "$luks" ]; then
  printf '%s\n' "$luks"
fi
# The bare metal fixes (guest-fix.sh step 7) leave their result in a file in the guest, VVR_BM_LOADER=... and VVR_BM_NET=...,
# printed so that the worker can fail the move on a failed network definition or loader.
if [ -n "${BARE_METAL:-}" ] && bm=$(LIBGUESTFS_BACKEND=direct virt-cat $KEY_ARGS -a "$BOOT_DEV" /var/lib/v2v/bm-fix.result 2>/dev/null) && [ -n "$bm" ]; then
  printf '%s\n' "$bm"
fi
# The network card driver step (bm-driver-install.sh) leaves VVR_BM_DRIVER=installed:<kernel> or failed:<why>.
if [ -n "${DRIVER_FILES:-}" ] && drv=$(LIBGUESTFS_BACKEND=direct virt-cat $KEY_ARGS -a "$BOOT_DEV" /var/lib/v2v/bm-driver.result 2>/dev/null) && [ -n "$drv" ]; then
  printf '%s\n' "$drv"
fi
