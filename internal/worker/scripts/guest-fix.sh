# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/guest-fix.sh; changed: step 5 turns on the serial console login.
# Runs inside the converted guest (through virt-customize), or against a test root when ROOT is set.
# 1. Static routes left by the source network: on Classic they sent VPC's DNS servers nowhere and the
#    server never left the starting state (P-03b).
# 2. Static network files become DHCP, and files that tie the guest to the old network card go.
# 3. cloud-init state is reset so the server takes VPC's settings on first boot.
R="${ROOT:-}"

# bm_net_tool names the network tool a guest uses, for the bare metal network definition (step 7), and writes nothing:
# BM_TOOL is netplan, networkmanager, ifupdown or networkd, or empty with BM_TOOL_WHY saying why not. SLES uses wicked and
# is not handled. ifupdown comes before networkd because Debian 12 ships the networkd unit whether or not it is used.
bm_net_tool() {
  BM_TOOL=
  BM_TOOL_WHY=
  has_network_files=
  for f in "$R"/etc/systemd/network/*.network; do
    if [ -e "$f" ]; then has_network_files=1; fi
  done
  if [ -d "$R/etc/netplan" ]; then BM_TOOL=netplan
  elif [ -d "$R/etc/NetworkManager" ]; then BM_TOOL=networkmanager
  elif [ -e "$R/usr/sbin/wicked" ] || [ -e "$R/sbin/wicked" ]; then BM_TOOL_WHY="the guest uses wicked (SLES), which this fix does not write a definition for"
  elif [ -e "$R/etc/network/interfaces" ] && [ -z "$has_network_files" ]; then BM_TOOL=ifupdown
  elif [ -e "$R/usr/lib/systemd/system/systemd-networkd.service" ] || [ -e "$R/lib/systemd/system/systemd-networkd.service" ]; then BM_TOOL=networkd
  else BM_TOOL_WHY="the guest has none of netplan, NetworkManager, ifupdown or systemd-networkd"
  fi
}

# BM_PROBE (bare metal, read only): print the network tool as one line and stop before anything is written. The after-first-copy
# checks run this against the copied disk: VVR_BM_NET_TOOL=<tool> or VVR_BM_NET_TOOL=unsupported:<why>.
if [ -n "${BM_PROBE:-}" ]; then
  bm_net_tool
  if [ -n "$BM_TOOL" ]; then echo "VVR_BM_NET_TOOL=$BM_TOOL"; else echo "VVR_BM_NET_TOOL=unsupported:$BM_TOOL_WHY"; fi
  exit 0
fi

rm -f "$R"/etc/sysconfig/network-scripts/route-* "$R"/etc/sysconfig/network-scripts/route6-*
rm -f "$R"/etc/udev/rules.d/70-persistent-net.rules

for f in "$R"/etc/sysconfig/network-scripts/ifcfg-*; do
  [ -e "$f" ] || continue
  case "$f" in *ifcfg-lo) continue ;; esac
  if grep -qiE '^BOOTPROTO="?(none|static)' "$f"; then
    grep -v -E '^(IPADDR[0-9]*|NETMASK[0-9]*|PREFIX[0-9]*|GATEWAY|DNS[0-9]*|IPV6ADDR|IPV6_DEFAULTGW|HWADDR|MACADDR)=' "$f" |
      sed 's/^BOOTPROTO=.*/BOOTPROTO=dhcp/' > "$f.vvr" && mv "$f.vvr" "$f"
  fi
done

for f in "$R"/etc/NetworkManager/system-connections/*.nmconnection; do
  [ -e "$f" ] || continue
  if grep -q '^method=manual' "$f"; then rm -f "$f"; fi
done

rm -rf "$R"/var/lib/cloud/instances "$R"/var/lib/cloud/instance "$R"/var/lib/cloud/data "$R"/var/lib/cloud/sem
rm -f "$R"/var/log/cloud-init.log "$R"/var/log/cloud-init-output.log
rm -f "$R"/etc/cloud/cloud.cfg.d/99-disable-network-config.cfg "$R"/etc/cloud/cloud.cfg.d/subiquity-disable-cloudinit-networking.cfg

# 4. With RESET_REGISTRATION=sles (licence ibm, spec 5.7) the guest's old SUSE registration is removed, so the guest
#    takes IBM's registration on first boot and not a stale one. A Red Hat guest needs nothing: IBM's first-boot
#    script cleans the old registration and registers anew (B-76).
case "${RESET_REGISTRATION:-}" in
sles)
  rm -f "$R"/etc/zypp/credentials.d/* "$R"/etc/SUSEConnect "$R"/etc/zypp/services.d/*
  ;;
esac

# 5. Serial console login (#188). VPC's console is serial only. A guest moved from vSphere usually has no console=ttyS0
#    and no serial getty, so the console shows nothing to log in to. IBM's custom image guide and its console page ask
#    for console=ttyS0 on the kernel line (vpc?topic=vpc-create-linux-custom-image, vpc?topic=vpc-vsi_is_connecting_console).
#    This adds console=ttyS0,115200 after any console= the guest has (console=tty0 goes first when it has none, so the
#    VGA console keeps working) and enables serial-getty@$SERIAL_TTY. It changes nothing a guest already has, and puts
#    /etc/default/grub back if the kernel line cannot be changed or the boot loader cannot be updated.
#    virt-customize does not print what a command prints, so the result goes to a file in the guest,
#    /var/lib/v2v/serial-console.result, as one line: VVR_SERIAL_CONSOLE=enabled, already, skipped:<why> or
#    failed:<why>. fix-guest.sh reads it back with virt-cat. The step never fails the fix.
SERIAL_TTY=ttyS0
SERIAL_ARG="console=ttyS0,115200"
# A bare metal move (BARE_METAL set) uses the server's console, COM2 (ttyS1), as IBM's own image does (S-286, D128).
if [ -n "${BARE_METAL:-}" ]; then
  SERIAL_TTY=ttyS1
  SERIAL_ARG="console=ttyS1,115200n8"
fi
SERIAL_RESULT="$R/var/lib/v2v/serial-console.result"
grubdef="$R/etc/default/grub"

serial_report() {
  mkdir -p "$R/var/lib/v2v" && printf 'VVR_SERIAL_CONSOLE=%s\n' "$1" > "$SERIAL_RESULT"
}

# serial_var prints a kernel line variable as grub-mkconfig sees it: the defaults file, then each grub.d snippet.
# With no name it prints both variables, in the order grub joins them.
serial_var() {
  sh -c '. "$1" || exit 1
for f in "$2"/etc/default/grub.d/*.cfg; do if [ -e "$f" ]; then . "$f" || exit 1; fi; done
case "$3" in
  "") printf "%s %s\n" "${GRUB_CMDLINE_LINUX-}" "${GRUB_CMDLINE_LINUX_DEFAULT-}" ;;
  *) eval "printf \"%s\\n\" \"\${$3-}\"" ;;
esac' _ "$grubdef" "$R" "${1:-}" 2>/dev/null
}

serial_restore() {
  if [ -e "$grubdef.vvr-orig" ]; then
    cat "$grubdef.vvr-orig" > "$grubdef" && unlink "$grubdef.vvr-orig"
  fi
}

serial_fail() {
  serial_restore
  serial_report "failed:$1"
}

serial_skip() {
  serial_restore
  serial_report "skipped:$1"
}

serial_console() {
  # An old result must never be read as this run's, even if this run cannot write one.
  if [ -e "$SERIAL_RESULT" ]; then unlink "$SERIAL_RESULT"; fi
  unit=
  for d in usr/lib/systemd/system lib/systemd/system; do
    if [ -e "$R/$d/serial-getty@.service" ]; then unit="/$d/serial-getty@.service"; break; fi
  done
  if [ -z "$unit" ]; then serial_skip "the guest has no systemd serial-getty unit"; return 0; fi
  link="$R/etc/systemd/system/getty.target.wants/serial-getty@$SERIAL_TTY.service"
  if [ -L "$R/etc/systemd/system/serial-getty@$SERIAL_TTY.service" ] &&
    [ "$(readlink "$R/etc/systemd/system/serial-getty@$SERIAL_TTY.service")" = /dev/null ]; then
    serial_skip "serial-getty@$SERIAL_TTY is masked in the guest"; return 0
  fi

  # grubby counts only when it manages boot entries here: it is packaged for distributions that do not use it.
  entries=
  if command -v grubby >/dev/null 2>&1; then entries=$(grubby --info=ALL 2>/dev/null | grep '^args=' || true); fi
  if [ ! -e "$grubdef" ] && [ -z "$entries" ]; then
    serial_skip "no /etc/default/grub and no boot entries from grubby, so the boot loader is not one this fix changes"
    return 0
  fi

  grub_needs=0
  if [ -e "$grubdef" ]; then
    eff=$(serial_var) || { serial_skip "/etc/default/grub or a grub.d file could not be read"; return 0; }
    if ! printf '%s\n' "$eff" | grep -q "console=$SERIAL_TTY"; then grub_needs=1; fi
  fi
  entries_need=0
  if [ -n "$entries" ] && printf '%s\n' "$entries" | grep -vq "console=$SERIAL_TTY"; then entries_need=1; fi
  changed=0

  if [ "$grub_needs" = 1 ]; then
    # Never edit the file unless the backup is in place; the edit only appends a line, which grub reads last.
    if ! cp -p "$grubdef" "$grubdef.vvr-orig"; then
      if [ -e "$grubdef.vvr-orig" ]; then unlink "$grubdef.vvr-orig"; fi
      serial_report "failed:could not back up /etc/default/grub"
      return 0
    fi
    var=GRUB_CMDLINE_LINUX
    if serial_var GRUB_CMDLINE_LINUX_DEFAULT | grep -q 'console='; then var=GRUB_CMDLINE_LINUX_DEFAULT; fi
    val="$SERIAL_ARG"
    if ! printf '%s\n' "$eff" | grep -q 'console='; then val="console=tty0 $SERIAL_ARG"; fi
    {
      if [ -s "$grubdef" ] && [ -n "$(tail -c 1 "$grubdef")" ]; then echo; fi
      printf '%s="${%s:+$%s }%s"\n' "$var" "$var" "$var" "$val"
    } >> "$grubdef" || { serial_fail "could not edit /etc/default/grub"; return 0; }
    if ! serial_var | grep -q "console=$SERIAL_TTY"; then
      serial_skip "the kernel line GRUB_CMDLINE_LINUX in /etc/default/grub is overridden or cannot be edited"
      return 0
    fi
    changed=1
  fi

  if [ -n "$entries" ]; then
    if [ "$entries_need" = 1 ]; then
      # grubby removes an argument of the same name before it adds one, so every console= the entries have goes in again.
      existing=$(printf '%s\n' "$entries" | grep -o 'console=[^ "]*' | grep -v "console=$SERIAL_TTY" | awk '!seen[$0]++' | tr '\n' ' ' || true)
      if [ -z "$existing" ]; then existing="console=tty0 "; fi
      grubby --update-kernel=ALL --args="${existing}$SERIAL_ARG" >/dev/null 2>&1 || {
        serial_fail "grubby could not update every boot entry"; return 0
      }
      changed=1
    fi
  elif [ "$grub_needs" = 1 ]; then
    if command -v update-grub >/dev/null 2>&1; then
      GRUB_DISABLE_OS_PROBER=true update-grub >/dev/null 2>&1 || { serial_fail "update-grub failed"; return 0; }
      GRUB_REGENERATED=1
    elif command -v grub2-mkconfig >/dev/null 2>&1 || command -v grub-mkconfig >/dev/null 2>&1; then
      cfg=
      for c in /boot/grub2/grub.cfg /boot/grub/grub.cfg; do
        if [ -e "$R$c" ]; then cfg="$c"; break; fi
      done
      if [ -z "$cfg" ]; then serial_skip "no grub.cfg to regenerate under /boot"; return 0; fi
      mk=grub2-mkconfig
      if ! command -v grub2-mkconfig >/dev/null 2>&1; then mk=grub-mkconfig; fi
      GRUB_DISABLE_OS_PROBER=true "$mk" -o "$cfg" >/dev/null 2>&1 || { serial_fail "$mk failed"; return 0; }
      GRUB_REGENERATED=1
    else
      serial_fail "no update-grub, grub2-mkconfig or grubby to apply the kernel argument"
      return 0
    fi
  fi
  if [ -e "$grubdef.vvr-orig" ]; then unlink "$grubdef.vvr-orig"; fi

  if [ ! -e "$link" ] && [ ! -L "$link" ]; then
    mkdir -p "$R/etc/systemd/system/getty.target.wants" && ln -s "$unit" "$link" || {
      if [ "$changed" = 1 ]; then
        serial_fail "the kernel argument was added but the login was not enabled: serial-getty@$SERIAL_TTY could not be enabled"
      else
        serial_fail "could not enable serial-getty@$SERIAL_TTY"
      fi
      return 0
    }
    changed=1
  fi
  if [ "$changed" = 1 ]; then serial_report enabled; else serial_report already; fi
}

# 5b. Bare metal only (BARE_METAL set, D128): GRUB's menu on the server's serial port (COM2, unit 1) at 115200 for 5
#     seconds, so a person at the console can choose an older kernel. IBM's own image hides the menu, and a guest
#     usually has the menu on the VGA console only. S-286 showed this menu on the console. The settings are appended to
#     /etc/default/grub (grub reads the last line), then the boot configuration is regenerated once, here or by step 5.
#     A failure is reported as the serial console result, which the worker turns into a warning.
BM_MENU_CHANGED=
BM_MENU_FAIL=
GRUB_REGENERATED=
BM_MENU="GRUB_TERMINAL=console serial|GRUB_SERIAL_COMMAND=serial --unit=1 --speed=115200|GRUB_TIMEOUT=5|GRUB_TIMEOUT_STYLE=menu"

bm_menu_set() {
  [ -e "$grubdef" ] || return 0
  need=0
  oldifs=$IFS
  IFS='|'
  for kv in $BM_MENU; do
    k=${kv%%=*}
    v=${kv#*=}
    if [ "$(serial_var "$k")" != "$v" ]; then need=1; fi
  done
  IFS=$oldifs
  [ "$need" = 1 ] || return 0
  if ! cp -p "$grubdef" "$grubdef.vvr-bm"; then
    if [ -e "$grubdef.vvr-bm" ]; then unlink "$grubdef.vvr-bm"; fi
    BM_MENU_FAIL="could not back up /etc/default/grub"
    return 0
  fi
  {
    if [ -s "$grubdef" ] && [ -n "$(tail -c 1 "$grubdef")" ]; then echo; fi
    printf 'GRUB_TERMINAL="console serial"\nGRUB_SERIAL_COMMAND="serial --unit=1 --speed=115200"\nGRUB_TIMEOUT=5\nGRUB_TIMEOUT_STYLE=menu\n'
  } >> "$grubdef" || { cat "$grubdef.vvr-bm" > "$grubdef"; unlink "$grubdef.vvr-bm"; BM_MENU_FAIL="could not edit /etc/default/grub"; return 0; }
  oldifs=$IFS
  IFS='|'
  for kv in $BM_MENU; do
    k=${kv%%=*}
    v=${kv#*=}
    if [ "$(serial_var "$k")" != "$v" ]; then
      IFS=$oldifs
      cat "$grubdef.vvr-bm" > "$grubdef"; unlink "$grubdef.vvr-bm"
      BM_MENU_FAIL="$k is set again by a file under /etc/default/grub.d, so the menu cannot be shown on the serial console"
      return 0
    fi
  done
  IFS=$oldifs
  unlink "$grubdef.vvr-bm"
  BM_MENU_CHANGED=1
}

bm_menu_regenerate() {
  [ "$BM_MENU_CHANGED" = 1 ] && [ -z "$GRUB_REGENERATED" ] || return 0
  if command -v update-grub >/dev/null 2>&1; then
    GRUB_DISABLE_OS_PROBER=true update-grub >/dev/null 2>&1 || { BM_MENU_FAIL="update-grub failed"; return 0; }
  else
    mk=grub2-mkconfig
    if ! command -v grub2-mkconfig >/dev/null 2>&1; then mk=grub-mkconfig; fi
    if ! command -v "$mk" >/dev/null 2>&1; then BM_MENU_FAIL="no update-grub or grub2-mkconfig to apply the menu settings"; return 0; fi
    cfg=
    for c in /boot/grub2/grub.cfg /boot/grub/grub.cfg; do
      if [ -e "$R$c" ]; then cfg="$c"; break; fi
    done
    if [ -z "$cfg" ]; then BM_MENU_FAIL="no grub.cfg to regenerate under /boot"; return 0; fi
    GRUB_DISABLE_OS_PROBER=true "$mk" -o "$cfg" >/dev/null 2>&1 || { BM_MENU_FAIL="$mk failed"; return 0; }
  fi
  GRUB_REGENERATED=1
}

if [ -n "${BARE_METAL:-}" ]; then bm_menu_set || BM_MENU_FAIL="the GRUB menu step stopped unexpectedly"; fi
serial_console || serial_report "failed:the serial console step stopped unexpectedly"
if [ -n "${BARE_METAL:-}" ]; then
  bm_menu_regenerate || BM_MENU_FAIL="the GRUB menu step stopped unexpectedly"
  if [ -n "$BM_MENU_FAIL" ]; then serial_report "failed:the GRUB menu on the serial console: $BM_MENU_FAIL"; fi
fi
# 6. LUKS root on a Debian or Ubuntu guest (#292, #306). libguestfs opens the encrypted volume under its own name,
#    luks-<uuid>, and the cryptsetup hook of update-initramfs only writes /conf/conf.d/cryptroot for a volume it is told
#    about by /etc/crypttab. The guest's crypttab names it differently (Ubuntu: dm_crypt-0), so the initramfs virt-v2v
#    built had no unlock settings and the guest stopped in (initramfs) without asking for the passphrase.
#    The hook (debian/initramfs/hooks/cryptroot in the cryptsetup source, generate_initrd_crypttab) copies every crypttab
#    entry whose options hold "initramfs" into the initramfs under the name written in crypttab, whether or not the
#    device is mapped under that name now. So this adds "initramfs" to the options of the guest's own passphrase entries
#    that name a volume by UUID, rebuilds the initramfs, puts crypttab back byte for byte, then checks that every
#    initramfs holds cryptroot settings whose target is the guest's own name. The initramfs then opens the volume as
#    dm_crypt-0, the same name systemd uses after the root is mounted, so the guest asks once.
#    The passphrase is never read or written here. A guest without update-initramfs (a dracut guest) is not touched.
#    The result goes to /var/lib/v2v/luks-initramfs.result as one line, VVR_LUKS_INITRAMFS=ok or failed:<why>, which
#    fix-guest.sh reads back and turns into a failed step.
LUKS_RESULT="$R/var/lib/v2v/luks-initramfs.result"
crypttab="$R/etc/crypttab"

luks_report() {
  mkdir -p "$R/var/lib/v2v" && printf 'VVR_LUKS_INITRAMFS=%s\n' "$1" > "$LUKS_RESULT"
}

# luks_awk <mode>: names prints the target name of each passphrase entry that names its volume by UUID; rewrite prints
# the crypttab with "initramfs" added to the options of those entries. When libguestfs has opened luks-<uuid> volumes
# (LUKS_MAPPED), only the entries for those UUIDs are taken, so a second passphrase volume is not pulled into the initramfs.
luks_awk() {
  awk -v mode="$1" -v mapped="$LUKS_MAPPED" '
    function pick(   u) {
      if ($0 ~ /^[[:space:]]*(#|$)/ || NF < 3) return 0
      u = $2
      if (u ~ /^UUID=/) u = substr(u, 6)
      else if (u ~ /^\/dev\/disk\/by-uuid\//) u = substr(u, 19)
      else return 0
      if ($3 != "none" && $3 != "-") return 0
      if (mapped != "" && index(" " mapped " ", " luks-" u " ") == 0) return 0
      return 1
    }
    {
      if (!pick()) { if (mode == "rewrite") print; next }
      if (mode == "names") { print $1; next }
      opts = (NF >= 4 && $4 != "-") ? $4 : ""
      if (("," opts ",") !~ /,initramfs,/) opts = (opts == "" ? "initramfs" : opts ",initramfs")
      print $1 " " $2 " " $3 " " opts
    }' "$crypttab"
}

luks_initramfs() {
  if [ -e "$LUKS_RESULT" ]; then unlink "$LUKS_RESULT"; fi
  command -v update-initramfs >/dev/null 2>&1 || return 0
  [ -f "$crypttab" ] || return 0
  grep -qv -e '^[[:space:]]*#' -e '^[[:space:]]*$' "$crypttab" || return 0
  LUKS_MAPPED=$(ls "$R/dev/mapper" 2>/dev/null | grep '^luks-' | tr '\n' ' ')
  names=$(luks_awk names)
  if [ -n "$names" ]; then
    cp -p "$crypttab" "$crypttab.vvr-orig" || { luks_report "failed:could not back up /etc/crypttab"; return 0; }
    luks_awk rewrite > "$crypttab.vvr-new" && cat "$crypttab.vvr-new" > "$crypttab" || {
      cat "$crypttab.vvr-orig" > "$crypttab"; unlink "$crypttab.vvr-orig"; unlink "$crypttab.vvr-new" 2>/dev/null
      luks_report "failed:/etc/crypttab could not be changed for the rebuild"; return 0
    }
    unlink "$crypttab.vvr-new"
  fi
  rc=0
  update-initramfs -u -k all >/dev/null 2>&1 || rc=$?
  if [ -e "$crypttab.vvr-orig" ]; then
    cat "$crypttab.vvr-orig" > "$crypttab" && unlink "$crypttab.vvr-orig" || {
      luks_report "failed:/etc/crypttab could not be put back as it was"; return 0
    }
  fi
  if [ "$rc" != 0 ]; then luks_report "failed:update-initramfs exited $rc"; return 0; fi
  # Only a root on /dev/mapper (encrypted root, or LVM on it) must have the settings: another crypt volume is no reason to stop.
  root_dev=$(awk '!/^[[:space:]]*#/ && $2 == "/" { print $1 }' "$R/etc/fstab" 2>/dev/null | head -n 1)
  case "$root_dev" in /dev/mapper/*) ;; *) luks_report ok; return 0 ;; esac
  found=0
  for f in "$R"/boot/initrd.img-*; do
    [ -f "$f" ] || continue
    found=1
    img=${f#"$R"}
    work=$(mktemp -d) || { luks_report "failed:no temporary directory to unpack $img"; return 0; }
    unmkinitramfs -d "$work" "$img" >/dev/null 2>&1
    cfg=$(find "$work" -path '*conf/conf.d/cryptroot' -type f 2>/dev/null | head -n 1)
    if [ -z "$cfg" ] || ! grep -q 'target=' "$cfg"; then
      rm -r -- "$work"
      luks_report "failed:$img has no conf/conf.d/cryptroot, so the guest would stop in (initramfs) and not ask for its passphrase"
      return 0
    fi
    for n in $names; do
      if ! grep -Fq -e "target=$n," "$cfg"; then
        rm -r -- "$work"
        luks_report "failed:$img opens the encrypted volume under another name than $n, the name in /etc/crypttab, so the guest would ask for its passphrase twice"
        return 0
      fi
    done
    rm -r -- "$work"
  done
  if [ "$found" = 0 ]; then luks_report "failed:no /boot/initrd.img-* was found to check for the cryptroot settings"; return 0; fi
  luks_report ok
}
luks_initramfs || luks_report "failed:the LUKS initramfs step stopped unexpectedly"

# 7. Bare metal only (BARE_METAL set, spec 3.7). Results go to /var/lib/v2v/bm-fix.result, one KEY=value line each, which
#    fix-guest.sh reads back: VVR_BM_LOADER=copied, present, skipped:<why> or failed:<why>, and VVR_BM_NET=netplan,
#    networkmanager, networkd or failed:<why>.
BM_RESULT="$R/var/lib/v2v/bm-fix.result"
BM_BACKUP="$R/var/lib/v2v/net-backup-bm"

bm_report() {
  mkdir -p "$R/var/lib/v2v" && printf 'VVR_BM_%s=%s\n' "$1" "$2" >> "$BM_RESULT"
}

# Fallback loader (S-286: the server's firmware starts a guest through its generic hard disk entry, which finds only
# \EFI\BOOT\BOOTX64.EFI). When that file is missing, the guest's own signed shim becomes it, with the guest's own GRUB
# and the small grub.cfg a distribution keeps beside it (what grub-install --removable does). No boot entry is written.
# FAT is not case sensitive, so names are found without regard to case.
bm_loader() {
  esp="$R/boot/efi"
  efi=$(find "$esp" -mindepth 1 -maxdepth 1 -type d -iname EFI 2>/dev/null | head -n 1)
  if [ -z "$efi" ]; then bm_report LOADER "skipped:no EFI system partition is mounted at /boot/efi"; return 0; fi
  bootdir=$(find "$efi" -mindepth 1 -maxdepth 1 -type d -iname BOOT 2>/dev/null | head -n 1)
  if [ -n "$bootdir" ] && [ -n "$(find "$bootdir" -maxdepth 1 -iname BOOTX64.EFI 2>/dev/null | head -n 1)" ]; then
    bm_report LOADER present; return 0
  fi
  src=
  shim=
  grubefi=
  for d in "$efi"/*; do
    [ -d "$d" ] || continue
    case $(basename "$d" | tr 'a-z' 'A-Z') in BOOT) continue ;; esac
    s=$(find "$d" -maxdepth 1 -iname shimx64.efi 2>/dev/null | head -n 1)
    g=$(find "$d" -maxdepth 1 -iname grubx64.efi 2>/dev/null | head -n 1)
    if [ -n "$s" ] || [ -n "$g" ]; then
      if [ -z "$src" ] || { [ -z "$shim" ] && [ -n "$s" ]; }; then src=$d; shim=$s; grubefi=$g; fi
    fi
  done
  if [ -z "$src" ]; then bm_report LOADER "failed:the EFI system partition has no shimx64.efi or grubx64.efi to use as the fallback loader"; return 0; fi
  dest="${bootdir:-$efi/BOOT}"
  mkdir -p "$dest" || { bm_report LOADER "failed:could not create EFI/BOOT"; return 0; }
  if [ -n "$shim" ]; then first=$shim; else first=$grubefi; fi
  cat "$first" > "$dest/BOOTX64.EFI" || { bm_report LOADER "failed:could not write EFI/BOOT/BOOTX64.EFI"; return 0; }
  if [ -n "$shim" ] && [ -n "$grubefi" ]; then cat "$grubefi" > "$dest/grubx64.efi" || { bm_report LOADER "failed:could not write EFI/BOOT/grubx64.efi"; return 0; }; fi
  cfgfile=$(find "$src" -maxdepth 1 -iname grub.cfg 2>/dev/null | head -n 1)
  if [ -n "$cfgfile" ]; then cat "$cfgfile" > "$dest/grub.cfg" || { bm_report LOADER "failed:could not write EFI/BOOT/grub.cfg"; return 0; }; fi
  bm_report LOADER copied
}

# bm_aside moves a source network definition into BM_BACKUP, keeping its path, so only one definition is left.
bm_aside() {
  rel=${1#"$R"/}
  mkdir -p "$BM_BACKUP/$(dirname "$rel")" && mv "$1" "$BM_BACKUP/$rel"
}

# bm_unit prints the guest path of a systemd unit file, or nothing.
bm_unit() {
  for d in usr/lib/systemd/system lib/systemd/system; do
    if [ -e "$R/$d/$1" ]; then echo "/$d/$1"; return 0; fi
  done
  return 0
}

# bm_enable links a unit into a .wants folder of the offline root, as systemctl enable does.
bm_enable() {
  u=$(bm_unit "$1")
  [ -n "$u" ] || return 0
  mkdir -p "$R/etc/systemd/system/$2.wants" || return 1
  if [ ! -e "$R/etc/systemd/system/$2.wants/$1" ] && [ ! -L "$R/etc/systemd/system/$2.wants/$1" ]; then
    ln -s "$u" "$R/etc/systemd/system/$2.wants/$1" || return 1
  fi
}

# bm_networkd_enable turns on systemd-networkd, and systemd-resolved only when the guest has it (with resolv.conf pointed
# at its stub, the original kept in the backup folder).
bm_networkd_enable() {
  [ -n "$(bm_unit systemd-networkd.service)" ] || return 1
  bm_enable systemd-networkd.service multi-user.target || return 1
  bm_enable systemd-networkd.socket sockets.target || return 1
  bm_enable systemd-networkd-wait-online.service network-online.target || return 1
  if [ -n "$(bm_unit systemd-resolved.service)" ]; then
    bm_enable systemd-resolved.service multi-user.target || return 1
    if [ ! -L "$R/etc/resolv.conf" ]; then
      if [ -e "$R/etc/resolv.conf" ]; then bm_aside_copy "$R/etc/resolv.conf" || return 1; rm -f "$R/etc/resolv.conf"; fi
      ln -s /run/systemd/resolve/stub-resolv.conf "$R/etc/resolv.conf" || return 1
    fi
  fi
}

# bm_aside_copy keeps a copy of a file that stays in place but is rewritten.
bm_aside_copy() {
  rel=${1#"$R"/}
  mkdir -p "$BM_BACKUP/$(dirname "$rel")" && cp -p "$1" "$BM_BACKUP/$rel"
}

# Network (D129, D58). One DHCP definition for whatever card the server has, matched by interface name (en*, the
# name the carried card keeps, D56) and not by the server's MAC address; every definition the source left, which may
# name or force its MAC address, is moved aside; cloud-init's network step is switched off (D129 replaces D57).
bm_net() {
  bm_net_tool
  kind=$BM_TOOL
  if [ -z "$kind" ]; then bm_report NET "failed:$BM_TOOL_WHY, so the network definition by interface name cannot be written"; return 0; fi
  for f in "$R"/etc/netplan/*.yaml "$R"/etc/NetworkManager/system-connections/*.nmconnection "$R"/etc/systemd/network/*.network; do
    [ -e "$f" ] || continue
    case "$f" in */60-v2v-bm.yaml | */v2v-bm.nmconnection | */60-v2v-bm.network) continue ;; esac
    bm_aside "$f" || { bm_report NET "failed:could not move $f aside"; return 0; }
  done
  for f in "$R"/etc/sysconfig/network-scripts/ifcfg-*; do
    [ -e "$f" ] || continue
    case "$f" in *ifcfg-lo) continue ;; esac
    bm_aside "$f" || { bm_report NET "failed:could not move $f aside"; return 0; }
  done
  case $kind in
  netplan)
    out="$R/etc/netplan/60-v2v-bm.yaml"; mode=600
    printf 'network:\n  version: 2\n  ethernets:\n    v2v-bm:\n      match:\n        name: "en*"\n      dhcp4: true\n' > "$out" ;;
  networkmanager)
    mkdir -p "$R/etc/NetworkManager/system-connections"
    out="$R/etc/NetworkManager/system-connections/v2v-bm.nmconnection"; mode=600
    printf '[connection]\nid=v2v-bm\ntype=ethernet\nautoconnect=true\n\n[match]\nmatch-device=interface-name:en*\n\n[ipv4]\nmethod=auto\n\n[ipv6]\nmethod=ignore\n' > "$out" ;;
  ifupdown)
    # interfaces keeps only the loopback and the include of interfaces.d; the source's stanzas are in the backup.
    if [ -e "$R/etc/network/interfaces" ]; then bm_aside_copy "$R/etc/network/interfaces" || { bm_report NET "failed:could not keep /etc/network/interfaces"; return 0; }; fi
    for f in "$R"/etc/network/interfaces.d/*; do
      [ -e "$f" ] || continue
      case "$f" in */v2v-bm) continue ;; esac
      bm_aside "$f" || { bm_report NET "failed:could not move $f aside"; return 0; }
    done
    mkdir -p "$R/etc/network/interfaces.d"
    printf 'source /etc/network/interfaces.d/*\n\nauto lo\niface lo inet loopback\n' > "$R/etc/network/interfaces" || { bm_report NET "failed:could not write /etc/network/interfaces"; return 0; }
    # classic ifupdown does not reliably take a pattern in a stanza, so the card is defined for systemd-networkd, as for a
    # networkd guest, and networkd is enabled below; ifupdown is left with the loopback only.
    bm_networkd_enable || { bm_report NET "failed:could not enable systemd-networkd"; return 0; }
    mkdir -p "$R/etc/systemd/network"
    out="$R/etc/systemd/network/60-v2v-bm.network"; mode=644
    printf '[Match]\nName=en*\n\n[Network]\nDHCP=yes\n' > "$out" ;;
  networkd)
    mkdir -p "$R/etc/systemd/network"
    out="$R/etc/systemd/network/60-v2v-bm.network"; mode=644
    printf '[Match]\nName=en*\n\n[Network]\nDHCP=yes\n' > "$out" ;;
  esac
  [ -s "$out" ] || { bm_report NET "failed:could not write ${out#"$R"}"; return 0; }
  chmod "$mode" "$out"
  if [ -d "$R/etc/cloud" ]; then
    mkdir -p "$R/etc/cloud/cloud.cfg.d" && printf 'network: {config: disabled}\n' > "$R/etc/cloud/cloud.cfg.d/99-disable-network-config.cfg" ||
      { bm_report NET "failed:could not switch off cloud-init's network step"; return 0; }
  fi
  bm_report NET "$kind"
}

if [ -n "${BARE_METAL:-}" ]; then
  if [ -e "$BM_RESULT" ]; then unlink "$BM_RESULT"; fi
  bm_loader || bm_report LOADER "failed:the fallback loader step stopped unexpectedly"
  bm_net || bm_report NET "failed:the network step stopped unexpectedly"
fi
exit 0
