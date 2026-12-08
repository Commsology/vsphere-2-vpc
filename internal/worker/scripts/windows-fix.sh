# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/windows-fix.sh; changed: SAN_POLICY_REG merged (B-3c).
set -euo pipefail
# BOOT_DEV is the written boot volume, VIRTIO_ISO the virtio-win ISO, VIOSTOR_REG the registry change that
# makes viostor a boot driver, SAN_POLICY_REG the change that brings every disk online at boot, ACTIVATE_PS1 the activation script (uploaded to ACTIVATE_DEST in the folder
# ACTIVATE_DIR), RHSRVANY_SRC the worker's rhsrvany.exe (uploaded to RHSRVANY_DEST), and SERVICE_REG the
# registry change that makes the activation script a service that starts at every boot. With
# TURN_OFF_CLOUDBASE_ACTIVATION set (licence keep, B-76) the guest's Cloudbase-Init licensing plugin is taken
# out of its plugin list, because on first boot it sets IBM's KMS server and would overwrite the guest's own.
export LIBGUESTFS_BACKEND=direct
# KEY_ARGS is empty or --key options naming files in /run/v2v-keys (no key value); the tools get it split on spaces on
# purpose, so a BitLocker volume is opened with its recovery key.
KEY_ARGS="${KEY_ARGS:-}"
work=/scratch/winfix
mnt="$work/iso"
cleanup() { umount "$mnt" > /dev/null 2>&1 || true; }
trap cleanup EXIT
mkdir -p "$mnt"

# the driver folder in the ISO is named for the Windows version; the build number is the reliable sign
info=$(virt-inspector $KEY_ARGS "$BOOT_DEV")
build=$(printf '%s\n' "$info" | sed -n 's|.*<build_id>\([0-9]*\)</build_id>.*|\1|p' | head -1)
product=$(printf '%s\n' "$info" | sed -n 's|.*<product_name>\(.*\)</product_name>.*|\1|p' | head -1)
dir=""
case "$build" in
  14393) dir=2k16 ;;
  17763) dir=2k19 ;;
  20348) dir=2k22 ;;
  26100) dir=2k25 ;;
esac
if [ -z "$dir" ]; then
  case "$product" in
    *"Windows Server 2016"*) dir=2k16 ;;
    *"Windows Server 2019"*) dir=2k19 ;;
    *"Windows Server 2022"*) dir=2k22 ;;
    *"Windows Server 2025"*) dir=2k25 ;;
  esac
fi
if [ -z "$dir" ]; then
  echo "the guest is not Windows Server 2016, 2019, 2022 or 2025 (build '$build', product '$product')" >&2
  exit 1
fi

mount -o loop,ro "$VIRTIO_ISO" "$mnt"
sys="$mnt/viostor/$dir/amd64/viostor.sys"
if [ ! -f "$sys" ]; then
  echo "the virtio-win ISO has no $sys" >&2
  exit 1
fi

if [ ! -f "$RHSRVANY_SRC" ]; then
  echo "the worker has no $RHSRVANY_SRC (package rhsrvany)" >&2
  exit 1
fi

printf '%s' "$ACTIVATE_PS1" > "$work/activate.ps1"

virt-customize $KEY_ARGS -a "$BOOT_DEV" \
  --mkdir "$ACTIVATE_DIR" \
  --upload "$work/activate.ps1:$ACTIVATE_DEST" \
  --upload "$sys:/Windows/System32/drivers/viostor.sys" \
  --upload "$RHSRVANY_SRC:$RHSRVANY_DEST"

# virt-win-reg of guestfs-tools 1.52.0 has no --key option (virt-win-reg(1)), so it cannot open a BitLocker volume. The
# registry change is done the way virt-win-reg does it inside: guestfish (which has --key, guestfish(1)) copies the
# SYSTEM hive out, hivexregedit(1) merges the .reg files into the copy, and guestfish puts the hive back.
printf '%s\n' "$VIOSTOR_REG" > "$work/viostor.reg"
printf '%s\n' "$SAN_POLICY_REG" > "$work/san-policy.reg"
printf '%s\n' "$SERVICE_REG" > "$work/vvr-activate.reg"
guestfish --ro $KEY_ARGS -a "$BOOT_DEV" -i download /Windows/System32/config/SYSTEM "$work/SYSTEM"
for reg in viostor san-policy vvr-activate; do
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$work/SYSTEM" "$work/$reg.reg"
done
# A Classic Windows guest carries Xen PV drivers that stop the first boot on VPC (0x0000DEAD, xen.sys). Each Xen service
# that exists in this guest is set to Start=4 and the UpperFilters of two classes are deleted. A guest with none is left
# as it is: a key merged for a service that is not there would be a stray service.
hivexregedit --export --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$work/SYSTEM" '\ControlSet001\Services' > "$work/services.reg"
printf 'Windows Registry Editor Version 5.00\n\n' > "$work/xen.reg"
found=""
# has_service NAME: the export has a key that ends in \Services\NAME, whatever prefix the export gives it, any letter case
has_service() {
  WANT="\\services\\$(printf %s "$1" | tr 'A-Z' 'a-z')]" awk 'BEGIN { w = ENVIRON["WANT"] } /^\[/ { l = tolower($0); n = length(w); if (length(l) >= n && substr(l, length(l) - n + 1) == w) f = 1 } END { exit f ? 0 : 1 }' "$work/services.reg"
}
for svc in $XEN_SERVICES; do
  if has_service "$svc"; then
    printf '%s\n' "$XEN_SERVICE_REG" | sed -e '1,2d' -e "s/@NAME@/$svc/" >> "$work/xen.reg"
    found="$found $svc"
  fi
done
if [ -n "$found" ]; then
  printf '%s\n' "$XEN_CLASS_REG" | sed '1,2d' >> "$work/xen.reg"
  hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$work/SYSTEM" "$work/xen.reg"
  echo "Xen drivers switched off in the copy:$found"
fi
guestfish $KEY_ARGS -a "$BOOT_DEV" -i upload "$work/SYSTEM" /Windows/System32/config/SYSTEM

if [ -n "${TURN_OFF_CLOUDBASE_ACTIVATION:-}" ]; then
  conf="/Program Files/Cloudbase Solutions/Cloudbase-Init/conf/cloudbase-init.conf"
  if virt-cat $KEY_ARGS -a "$BOOT_DEV" "$conf" > "$work/cloudbase-init.conf" 2> /dev/null; then
    virt-edit $KEY_ARGS -a "$BOOT_DEV" "$conf" -e '$_ = "" if /licensing\.WindowsLicensingPlugin/'
    if virt-cat $KEY_ARGS -a "$BOOT_DEV" "$conf" | grep WindowsLicensingPlugin > /dev/null; then
      echo "the Cloudbase-Init licensing plugin is still in $conf" >&2
      exit 1
    fi
  fi
fi
