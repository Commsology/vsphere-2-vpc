set -u
# DEV is the BitLocker volume, as a device path. Prints the volume's key protectors from its header, then the version of
# this worker's cryptsetup ("cryptsetup-version 2.8.9"); nothing is unlocked or written. A protector "VMK protected with
# clear key" is what BitLocker adds when protection is suspended; cryptsetup opens such a volume from 2.8.2.
cryptsetup bitlkDump "$DEV" 2>/dev/null | grep -a 'Protection:' || true
echo "cryptsetup-version $(cryptsetup --version 2>/dev/null | awk '{print $2}')"
exit 0
