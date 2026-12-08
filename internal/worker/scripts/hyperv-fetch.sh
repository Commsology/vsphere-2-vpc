set -euo pipefail
# Starts the fetch of a Hyper-V VM's disks and returns at once; the fetch runs detached, so a dropped SSH connection does
# not stop a copy that takes a long time. It mounts the host's SMB share read-only and writes each disk, in the order
# given, onto its target volume with qemu-img.
#
# The control side sends TARGET_DEVS, NO_ENCRYPTION and WHOLE_DRIVE (1 when the targets are bare metal drives, which are
# written whole, zeros included) in the script text; none is a secret. Standard input holds the
# secrets and the disks, every value as base64 so that no character in a password or a path can change what a line
# means: "SHARE <//host/name>", "USER <user name, or DOMAIN\user>", "PASS <password>", then one "DISK <device> <vhdx|vpc>
# <path below the share, forward slashes>" per disk, boot disk first. The password is never in this script, a command
# line or an environment variable: it goes into a credentials file in a memory-backed folder, mount.cifs reads that,
# and the file is deleted as soon as the mount has been tried, so the detached copy never holds it. The share is mounted
# with SMB 3 encryption (seal) unless NO_ENCRYPTION is 1. With "KRBREALM <realm>" and "KRBCONF <krb5.conf text>" lines the
# share is read with Kerberos instead: the script writes the settings to the system's /etc/krb5.conf, gets a ticket with
# kinit (the password on its standard input) into the default ticket cache and mounts with vers=3.1.1 and sec=krb5i, which
# signs every packet, so a host that requires strict SMB signing accepts it. The kernel's helper for Kerberos mounts
# (cifs.upcall) sees only the system settings file and the default cache (/tmp/krb5cc_<uid>), never a private one (lab run
# B-26), and the worker is a VSI that exists for one move, so both are used. Kerberos needs the share's host name, which the
# VPC resolver may not know: a "HOSTADDR <ip>" line pins that name to that address in /etc/hosts for the fetch. With no
# HOSTADDR the name must resolve already, or the script stops and names the missing pin. There is no credentials file; the
# ticket (a file in a memory-backed folder, kinit -l 12h) is destroyed with kdestroy and the pin removed when the fetch ends or fails. HV_STATE, HV_SECRETS, HV_MOUNT,
# HV_RUNFS, HV_DEV_DIR, HV_FILE_TARGETS (1 lets a target be a plain file), HV_POLL, HV_KRB5CONF and HV_HOSTS are for the tests, which run this script off the worker.
umask 077
state=${HV_STATE:-/scratch}
secrets=${HV_SECRETS:-/run/v2v-hyperv}
mnt=${HV_MOUNT:-/mnt/v2v-hyperv}
runfs=${HV_RUNFS:-/run}
krb5conf=${HV_KRB5CONF:-/etc/krb5.conf}
hostsfile=${HV_HOSTS:-/etc/hosts}
devdir=${HV_DEV_DIR:-/dev}
# the ticket cache is a file in a memory-backed folder, named by default_ccache_name in the system settings file, so that
# cifs.upcall and kinit both find it as their default and the ticket never reaches a disk
krbcc=${HV_KRBCC_DIR:-/run/v2v-hyperv-krb}
fail() { echo "$1" >&2; exit "${2:-1}"; }

mkdir -p "$state"
# An earlier fetch of this move (a resumed move starts again) is stopped first: two fetches would write one volume.
if [ -f "$state/hyperv.pid" ]; then
  old=$(cat "$state/hyperv.pid" 2>/dev/null || true)
  case "$old" in '' | *[!0-9]*) old= ;; esac
  if [ -n "$old" ] && kill -0 "$old" 2>/dev/null; then
    kill -TERM -- "-$old" 2>/dev/null || kill -TERM "$old" 2>/dev/null || true
    for _ in $(seq 1 30); do kill -0 "$old" 2>/dev/null || break; sleep 1; done
    if kill -0 "$old" 2>/dev/null; then fail "an earlier Hyper-V fetch (process $old) is still running"; fi
  fi
fi
# its share is unmounted before a new one is mounted; the mount point is never removed while it is mounted
if findmnt -n "$mnt" > /dev/null 2>&1; then
  umount "$mnt" 2> /dev/null || umount -l "$mnt" || fail "could not unmount the share of an earlier fetch"
fi
rmdir "$mnt" 2> /dev/null || true

# /run is memory-backed on the worker image; if it is not, the password would reach a disk, so nothing is written.
fstype=$(findmnt -n -o FSTYPE "$runfs" 2> /dev/null || true)
[ "$fstype" = tmpfs ] || fail "$runfs is not a tmpfs on this worker (it is '${fstype:-unknown}'), so the share's credentials are not written" 4

decode() { printf '%s' "$1" | base64 -d 2> /dev/null; }
share= user= pass= krbrealm= krbconf= hostaddr=
disks=
while IFS=' ' read -r tag a b c; do
  case "$tag" in
    SHARE) share=$(decode "$a") || fail "unexpected share" ;;
    USER) user=$(decode "$a") || fail "unexpected user name" ;;
    PASS) pass=$(decode "$a") || fail "unexpected password" ;;
    KRBREALM) krbrealm=$(decode "$a") || fail "unexpected Kerberos realm" ;;
    KRBCONF) krbconf=$(decode "$a") || fail "unexpected Kerberos settings" ;;
    HOSTADDR) hostaddr=$(decode "$a") || fail "unexpected host address" ;;
    DISK)
      case "$a" in '' | *[!a-z0-9]*) fail "unexpected device name" ;; esac
      [ -b "$devdir/$a" ] || [ "${HV_FILE_TARGETS:-}" = 1 ] || fail "the target $a ($devdir/$a) is not a block device, so nothing was written"
      case "$b" in vhdx | vpc) ;; *) fail "unexpected disk format" ;; esac
      path=$(decode "$c") || fail "unexpected disk path"
      case "$path" in
        '' | /* | .. | ../* | */.. | */../* | *[[:cntrl:]]* | *\"* | *\\*) fail "unexpected disk path" ;;
      esac
      disks="$disks$a $b $c
"
      ;;
    *) fail "unexpected input" ;;
  esac
done
case "$share" in
  //*/*) ;;
  *) fail "the share is not an SMB path" ;;
esac
case "$share" in *[[:cntrl:]]* | *\"* | *\\* | *,*) fail "the share holds a character the worker does not accept" ;; esac
case "$user" in '' | *[[:cntrl:]]*) fail "unexpected user name" ;; esac
case "$pass" in '' | *[[:cntrl:]]*) fail "unexpected password" ;; esac
[ -n "$disks" ] || fail "no disks were given"
if [ -n "$krbrealm$krbconf" ]; then
  case "$krbrealm" in '' | *[!A-Za-z0-9.-]* | [.-]*) fail "unexpected Kerberos realm" ;; esac
  [ -n "$krbconf" ] || fail "unexpected Kerberos settings"
  case "$krbconf" in *[![:print:][:space:]]*) fail "unexpected Kerberos settings" ;; esac
  case "$user" in *\\* | *@*) fail "unexpected user name" ;; esac
fi
# a host address is only for a Kerberos fetch, and is an address and nothing else: it goes into a line of /etc/hosts
if [ -n "$hostaddr" ]; then
  [ -n "$krbrealm" ] || fail "unexpected host address"
  case "$hostaddr" in *[!0-9A-Fa-f:.]*) fail "unexpected host address" ;; esac
  case "$hostaddr" in *[0-9A-Fa-f]*) ;; *) fail "unexpected host address" ;; esac
fi
pinmark='# v2v-hyperv'
sharehost=${share#//}
sharehost=${sharehost%%/*}
# the pin and the ticket are taken away whenever this script stops before the detached copy has started
unpin() {
  [ -f "$hostsfile" ] || return 0
  grep -v -- "$pinmark" "$hostsfile" > "$hostsfile.v2v-tmp" 2> /dev/null || true
  cat "$hostsfile.v2v-tmp" > "$hostsfile" 2> /dev/null || true
  rm -f "$hostsfile.v2v-tmp"
}
krbup=

started=
trap 'if [ -z "$started" ]; then rm -rf "$secrets"; if [ -n "$krbup" ]; then kdestroy > /dev/null 2>&1 || true; rm -rf "$krbcc"; unpin; fi; fi' EXIT
rm -rf "$secrets"
mkdir -m 0700 "$secrets"
if [ -n "$krbrealm" ]; then
  # the default cache and the system settings file, as cifs.upcall reads them: no private ones may be named
  unset KRB5CCNAME KRB5_CONFIG
  krbup=1
  rm -rf "$krbcc"
  mkdir -m 0700 "$krbcc"
  { printf '%s\n' "$krbconf"; printf '\n[libdefaults]\n  default_ccache_name = FILE:%s/krb5cc_%%{uid}\n' "$krbcc"; } > "$krb5conf"
  unpin
  case "$sharehost" in '' | *[!A-Za-z0-9.-]*) fail "the SMB share could not be mounted: the host name $sharehost is not one the worker accepts" 3 ;; esac
  if [ -n "$hostaddr" ]; then printf '%s %s %s\n' "$hostaddr" "$sharehost" "$pinmark" >> "$hostsfile"; fi
  if ! getent hosts "$sharehost" > /dev/null 2>&1; then
    fail "the SMB share could not be mounted: the worker cannot resolve the host name $sharehost, which Kerberos needs; set HYPERV_HOST_ADDR to its IP address so the worker can pin the name" 3
  fi
  if ! kerr=$(printf '%s\n' "$pass" | kinit -l 12h "$user@$krbrealm" 2>&1); then
    pass=
    fail "the SMB share could not be mounted: could not get a Kerberos ticket for $user@$krbrealm: $(printf '%s' "$kerr" | tail -n 2 | tr '\n' ' ')" 3
  fi
  pass=
  opts="ro,nosuid,nodev,noexec,vers=3.1.1,sec=krb5i,cruid=$(id -u)"
else
  domain=
  case "$user" in
    *\\*)
      domain=${user%%\\*}
      user=${user#*\\}
      ;;
  esac
  {
    printf 'username=%s\n' "$user"
    printf 'password=%s\n' "$pass"
    if [ -n "$domain" ]; then printf 'domain=%s\n' "$domain"; fi
  } > "$secrets/cred"
  chmod 0600 "$secrets/cred"
  pass=
  opts="ro,nosuid,nodev,noexec,credentials=$secrets/cred,vers=3.0"
fi
if [ "${NO_ENCRYPTION:-0}" != 1 ]; then opts="$opts,seal"; fi
mkdir -p "$mnt"
if ! err=$(mount -t cifs "$share" "$mnt" -o "$opts" 2>&1); then
  rm -rf "$secrets"
  rmdir "$mnt" 2> /dev/null || true
  fail "the SMB share could not be mounted: $(printf '%s' "$err" | tail -n 2 | tr '\n' ' ')" 3
fi
# the mount holds the session; the credentials file has done its work. A Kerberos mount keeps the ticket in the default cache
# and the name pin until the fetch ends, because the kernel asks for the ticket and the name again if the session reconnects.
rm -rf "$secrets"
rm -f "$state/hyperv.exit" "$state/hyperv.log" "$state/hyperv.progress" "$state/hyperv.disks" "$state/hyperv.cleared" "$state/hyperv-convert.out"
printf '%s' "$disks" > "$state/hyperv.disklist"

# The run script is a quoted heredoc: nothing in it is expanded here.
declare -f zero_range clear_tail > "$state/hyperv-run.sh"
cat >> "$state/hyperv-run.sh" <<'RUN'
set -uo pipefail
umask 077
log=$HV_STATE/hyperv.log
exec >> "$log" 2>&1
state=$HV_STATE secrets=$HV_SECRETS mnt=$HV_MOUNT devdir=${HV_DEV_DIR:-/dev} poll=${HV_POLL:-5}
progress() { printf '%s\n' "$*" > "$state/hyperv.progress.tmp" && mv "$state/hyperv.progress.tmp" "$state/hyperv.progress"; }
# the share is unmounted and the credentials are gone on every exit, success or failure; so are a Kerberos ticket and the
# name pin of the host
finish() {
  rm -rf "$secrets"
  if [ "${HV_KERBEROS:-}" = 1 ]; then
    kdestroy > /dev/null 2>&1 || true
    rm -rf "$HV_KRBCC_DIR"
    if [ -f "$HV_HOSTS" ]; then
      grep -v -- "$HV_PINMARK" "$HV_HOSTS" > "$HV_HOSTS.v2v-tmp" 2> /dev/null || true
      cat "$HV_HOSTS.v2v-tmp" > "$HV_HOSTS" 2> /dev/null || true
      rm -f "$HV_HOSTS.v2v-tmp"
    fi
  fi
  umount "$mnt" 2> /dev/null || umount -l "$mnt" 2> /dev/null || true
  rmdir "$mnt" 2> /dev/null || true
  echo "$1" > "$state/hyperv.exit.tmp" && mv "$state/hyperv.exit.tmp" "$state/hyperv.exit"
  exit "$1"
}
trap 'echo "the fetch was stopped"; finish 8' TERM INT
unsafe() { echo "the disk image is not one the worker will take: $(printf '%s' "$1" | tr -cd '[:print:]')"; finish 9; }

disklist=$(cat "$state/hyperv.disklist")
total=0
while IFS=' ' read -r dev _ _; do
  [ -n "$dev" ] || continue
  n=$(blockdev --getsize64 "$devdir/$dev" 2> /dev/null || echo 0)
  total=$((total + n))
done <<< "$disklist"
written=0
progress "write 0 $total"
while IFS=' ' read -r dev fmt path64; do
  [ -n "$dev" ] || continue
  path=$(printf '%s' "$path64" | base64 -d) || { echo "the disk path for $dev cannot be read"; finish 5; }
  file="$mnt/$path"
  { [ -f "$file" ] && [ ! -L "$file" ]; } || { echo "the disk file $path is not on the share, or is not a plain file"; finish 5; }
  # the format is named by the control side, so the image's own header is never asked what it is. An image must have no
  # backing file and no file of its own but itself (the rule of worker.CheckDiskInfo, applied to qemu-img's own description)
  # only standard output is read as the description; standard error is kept apart, so nothing qemu-img warns about
  # can be read as part of it
  qerr=$(mktemp)
  info=$(qemu-img info --output=json -f "$fmt" "$file" 2> "$qerr") || { echo "qemu-img could not read $path: $(tail -n 2 "$qerr")"; rm -f "$qerr"; finish 5; }
  rm -f "$qerr"
  # qemu-img info JSON is read as JSON, not as text: newer qemu lists the file layer as a child with its own "format" and
  # "filename" before the image's own. The top-level format is the one that counts; every key ending in "filename"
  # (a backing file, an extent, a child) must be plain "filename" and the disk file itself (the rule of worker.CheckDiskInfo)
  verdict=$(printf '%s' "$info" | python3 -I -c '
import json, sys
fmt, file = sys.argv[1], sys.argv[2]
text = sys.stdin.read()
j = json.loads(text)
if not isinstance(j, dict): sys.exit(1)
if j.get("format") != fmt:
    print("format " + str(j.get("format"))); sys.exit(0)
seen = []
def walk(o):
    if isinstance(o, dict):
        for k, v in o.items():
            if k.endswith("filename"):
                seen.append((k, v))
            walk(v)
    elif isinstance(o, list):
        for v in o:
            walk(v)
walk(j)
if any(k != "filename" for k, _ in seen): print("backing")
elif any(v != file for _, v in seen): print("foreign")
elif not seen: print("none")
else: print("ok %d" % j.get("virtual-size", 0))
' "$fmt" "$file" 2> /dev/null) || verdict=unreadable
  case "$verdict" in
    ok\ *) ;;
    format*) unsafe "$path is a ${verdict#format } image, not a $fmt image" ;;
    backing) unsafe "the image $path names a backing or data file" ;;
    foreign) unsafe "the image $path names a file that is not the disk file itself" ;;
    none) unsafe "the image $path names no file" ;;
    *) unsafe "qemu-img gave no readable description of $path" ;;
  esac
  devsize=$(blockdev --getsize64 "$devdir/$dev" 2> /dev/null || echo 0)
  vsize=${verdict#ok }
  if [ "${devsize:-0}" -gt 0 ] && [ "${vsize:-0}" -gt "$devsize" ]; then
    echo "the disk $path is $vsize bytes and its volume $dev holds $devsize"
    finish 7
  fi
  # a bare metal drive holds the stock image's data: -S 0 writes the zeros too, so none of it is left under the disk
  zero=()
  if [ "${WHOLE_DRIVE:-}" = 1 ]; then zero=(-S 0); fi
  qemu-img convert -p ${zero[@]+"${zero[@]}"} -f "$fmt" -O raw "$file" "$devdir/$dev" > "$state/hyperv-convert.out" 2>&1 &
  qpid=$!
  while kill -0 "$qpid" 2> /dev/null; do
    pct=$(tr '\r' '\n' < "$state/hyperv-convert.out" | grep -o '[0-9.]*/100%' | tail -n 1 | cut -d/ -f1)
    part=$(awk -v p="${pct:-0}" -v s="$devsize" 'BEGIN { printf "%d", p * s / 100 }')
    progress "write $((written + part)) $total"
    sleep "$poll"
  done
  wait "$qpid"
  rc=$?
  if [ "$rc" -ne 0 ]; then
    # qemu-img says which side failed: "error while reading" is the VHDX on the share, "error while writing" the volume
    if grep -q "error while reading" "$state/hyperv-convert.out"; then
      echo "qemu-img could not read $path from the share (exit $rc)"
      tr '\r' '\n' < "$state/hyperv-convert.out" | tail -n 4
      finish 10
    fi
    echo "qemu-img could not write $path onto $dev (exit $rc)"
    tr '\r' '\n' < "$state/hyperv-convert.out" | tail -n 4
    finish 6
  fi
  # a volume or drive can be larger than the disk: what lies after the disk's bytes is cleared before anything reads the disk. A
  # bare metal drive is reused between runs, so it can end in the backup partition table of the guest it held before (#581).
  cleared=$(clear_tail "$devdir/$dev" "$vsize") || { echo "could not clear what lies after the disk on $dev"; finish 6; }
  echo "$dev ${cleared#cleared }" >> "$state/hyperv.cleared"
  written=$((written + devsize))
  echo "$dev $devsize" >> "$state/hyperv.disks"
  progress "write $written $total"
done <<< "$disklist"
sync
progress "done $written $total"
finish 0
RUN
HV_STATE="$state" HV_SECRETS="$secrets" HV_MOUNT="$mnt" HV_DEV_DIR="${HV_DEV_DIR:-/dev}" HV_POLL="${HV_POLL:-5}" WHOLE_DRIVE="${WHOLE_DRIVE:-}" \
  HV_KERBEROS="${krbrealm:+1}" HV_HOSTS="$hostsfile" HV_PINMARK="$pinmark" HV_KRBCC_DIR="$krbcc" \
  setsid nohup bash "$state/hyperv-run.sh" > /dev/null 2>&1 < /dev/null &
echo $! > "$state/hyperv.pid"
started=1
echo started
