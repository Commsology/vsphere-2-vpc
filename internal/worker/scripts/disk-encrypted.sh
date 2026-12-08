set -u
# DEVS is the devices to look at, as device paths. Prints "<device> <volume> <type>" for each LUKS or BitLocker volume
# blkid finds on them. blkid reads the volume headers; nothing is opened or written.
for d in $DEVS; do
  for p in $(lsblk -n -r -o PATH "$d" 2>/dev/null); do
    t=$(blkid -p -o value -s TYPE "$p" 2>/dev/null || true)
    case "$t" in
    crypto_LUKS | BitLocker) echo "$d $p $t" ;;
    esac
  done
done
exit 0
