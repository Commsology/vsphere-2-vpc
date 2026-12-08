# Installs the network card driver packages of a bare metal move in the guest, after the final pass (spec 3.7, D124, D125).
# Runs inside the converted guest through virt-customize with no network (fix-guest.sh uploads the packages fetched into
# the worker's cache to /var/cache/v2v-bm-driver first), or against a test root when ROOT is set. It runs before
# guest-fix.sh, whose LUKS step rebuilds every initramfs again afterwards.
# DRIVER_KERNEL is the kernel GRUB boots before the step; DRIVER_MODE is same-kernel (the packages add the driver to that
# kernel, and no other kernel may be added) or newer-kernel (the packages add a newer kernel, which becomes the default
# boot entry; the old kernel stays installed and in the menu).
# dpkg installs the files alone: no package source is read. dpkg --refuse-downgrade skips a package it would downgrade
# and still exits 0, so before it runs each package's version is compared with the guest's, and a package the guest
# upgraded after the fetch stops the step. The result is one line in /var/lib/v2v/bm-driver.result,
# VVR_BM_DRIVER=installed:<the kernel that will boot>, failed:<why>, or guest-newer:<package> <guest version> <fetched
# version>, which fix-guest.sh reads back.
R="${ROOT:-}"
D="$R/var/cache/v2v-bm-driver"
RESULT="$R/var/lib/v2v/bm-driver.result"
LOG="$R/var/lib/v2v/bm-driver.log"
grubdef="$R/etc/default/grub"
grubenv="$R/boot/grub/grubenv"

report() { mkdir -p "$R/var/lib/v2v" && printf 'VVR_BM_DRIVER=%s\n' "$1" > "$RESULT"; }
fail() {
  rm -r -f "$D"
  report "failed:$1"
  exit 0
}
# guest_newer stops the step when the guest has a newer version of a package than the fetched file. Nothing is installed.
guest_newer() {
  rm -r -f "$D"
  report "guest-newer:$1 $2 $3"
  exit 0
}
# kernels lists the kernels GRUB can boot: a /boot/vmlinuz and a module folder.
kernels() {
  for f in "$R"/boot/vmlinuz-*; do
    [ -f "$f" ] || continue
    v=${f##*/vmlinuz-}
    if [ -d "$R/lib/modules/$v" ]; then echo "$v"; fi
  done
}
has_ionic() {
  cat "$R/lib/modules/$1/modules.dep" "$R/lib/modules/$1/modules.builtin" 2>/dev/null | grep -Eq '(^|/)ionic\.ko(\.[A-Za-z0-9]+)?(:|$)'
}
# grub_default prints GRUB_DEFAULT as the defaults file and then /etc/default/grub.d set it, last one wins, without quotes.
grub_default() {
  for f in "$grubdef" "$R"/etc/default/grub.d/*.cfg; do
    if [ -f "$f" ]; then cat "$f"; fi
  done | sed -n 's/^[[:space:]]*GRUB_DEFAULT=//p' | tail -n 1 | sed -e 's/^"\(.*\)"$/\1/' -e "s/^'\(.*\)'$/\1/"
}

if [ -e "$RESULT" ]; then unlink "$RESULT"; fi
case "${DRIVER_MODE:-}" in same-kernel | newer-kernel) ;; *) fail "unknown driver mode ${DRIVER_MODE:-}" ;; esac
old="${DRIVER_KERNEL:-}"
[ -n "$old" ] || fail "no kernel was given"
debs=$(find "$D" -maxdepth 1 -type f -name '*.deb' 2>/dev/null | sort)
[ -n "$debs" ] || fail "no driver package was uploaded to the guest"
before=$(kernels)
# dpkg --refuse-downgrade skips a package the guest has at a newer version and exits 0, so no package is installed until
# every fetched file is known to be at least as new as the guest's own.
for f in $debs; do
  pkg=$(dpkg-deb -f "$f" Package) || fail "the package name of $f could not be read"
  fetched=$(dpkg-deb -f "$f" Version) || fail "the version of $f could not be read"
  have=$(dpkg-query -W -f='${Version}' "$pkg" 2>/dev/null) || have=
  if [ -n "$have" ] && dpkg --compare-versions "$have" gt "$fetched"; then guest_newer "$pkg" "$have" "$fetched"; fi
done
mkdir -p "$R/var/lib/v2v"
# shellcheck disable=SC2086 # the file names were checked against a pattern without spaces before upload
DEBIAN_FRONTEND=noninteractive dpkg --refuse-downgrade -i $debs > "$LOG" 2>&1 || fail "dpkg could not install the packages: $(grep . "$LOG" | tail -n 1)"
rm -r -f "$D"
new=
for k in $(kernels); do
  printf '%s\n' "$before" | grep -Fxq -- "$k" || new="$new $k"
done
# shellcheck disable=SC2086 # kernel versions have no spaces
# shellcheck disable=SC2086 # kernel versions have no spaces
new=$(printf '%s\n' $new | grep . | sort -V | tail -n 1)

if [ "$DRIVER_MODE" = same-kernel ]; then
  [ -z "$new" ] || fail "the packages added kernel $new, and nicDriver same-kernel keeps the guest on $old"
  k=$old
else
  [ -n "$new" ] || fail "the packages added no new kernel"
  k=$new
  [ "$(kernels | sort -V | tail -n 1)" = "$k" ] || fail "kernel $k is not the newest kernel in the guest, so GRUB would not list it first"
fi

depmod -a "$k" >> "$LOG" 2>&1 || fail "depmod failed for kernel $k"
has_ionic "$k" || fail "kernel $k has no ionic driver after the packages were installed"
if [ -f "$R/boot/initrd.img-$k" ]; then
  update-initramfs -u -k "$k" >> "$LOG" 2>&1 || fail "update-initramfs failed for kernel $k"
else
  update-initramfs -c -k "$k" >> "$LOG" 2>&1 || fail "update-initramfs could not create the initramfs of kernel $k"
fi

# A newer kernel boots by default: GRUB lists the newest kernel first, so the first entry is made the default. A guest
# that saves its entry has the saved one cleared; a guest whose GRUB_DEFAULT names another entry gets GRUB_DEFAULT=0
# added at the end of its defaults file. A one-time next entry is cleared in either case. The old kernel is kept.
if [ "$DRIVER_MODE" = newer-kernel ]; then
  if [ -f "$grubenv" ]; then grub-editenv "$grubenv" unset next_entry >> "$LOG" 2>&1 || fail "could not clear next_entry in grubenv"; fi
  case "$(grub_default)" in
  "" | 0) ;;
  saved)
    if [ -f "$grubenv" ]; then grub-editenv "$grubenv" unset saved_entry >> "$LOG" 2>&1 || fail "could not clear the saved boot entry"; fi
    ;;
  *)
    nl=
    if [ -s "$grubdef" ] && [ -n "$(tail -c 1 "$grubdef")" ]; then nl=1; fi
    {
      if [ -n "$nl" ]; then echo; fi
      echo "# vsphere-2-vpc: the newer kernel added for the bare metal server's network card boots by default (nicDriver newer-kernel)"
      echo "GRUB_DEFAULT=0"
    } >> "$grubdef" || fail "could not set GRUB_DEFAULT in /etc/default/grub"
    [ "$(grub_default)" = 0 ] || fail "GRUB_DEFAULT is set again under /etc/default/grub.d, so the newer kernel cannot be made the default"
    ;;
  esac
  GRUB_DISABLE_OS_PROBER=true update-grub >> "$LOG" 2>&1 || fail "update-grub failed"
  for c in "$R/boot/grub/grub.cfg" "$R/boot/grub2/grub.cfg"; do
    [ -f "$c" ] || continue
    grep -q "vmlinuz-$old" "$c" || fail "the old kernel $old is no longer in the boot menu"
  done
fi
report "installed:$k"
exit 0
