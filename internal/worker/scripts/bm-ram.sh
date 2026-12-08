set -euo pipefail
# Runs the bare metal server from RAM so the worker can write its boot drive (spec 3.5, D119). Run as root over SSH,
# in two steps from two SSH sessions, because restarting sshd ends the first one:
#   MODE=start    copies the root into a RAM disk, moves to it, restarts networking, SSH and the services that
#                 were running. Prints "boot-drive=/dev/<name>", the drive the stock image booted from, found
#                 inside the OS because the API names no boot drive (S-354).
#   MODE=release  from a new session, frees the old root (every mount namespace that holds it, every process
#                 that holds it, every mount from the boot drive) and rereads the drive's partition table.
#                 Exit 3 and "still held" if the reread fails, so the engine can retry once and record it.
#   MODE=kexec    for an image whose kernel keeps the drive held after the pivot (RHEL, S-354; D141 to D146): copies
#                 the root into a RAM disk as start does, makes the copy the tool's environment (root logs in with
#                 the login user's key, cloud-init off, the boot drive's serial number kept), packs it into an
#                 initramfs with the copy agent ($AGENT), loads it with the server's own kernel, and starts it with
#                 kexec, detached. Needs LOGIN and MARKER. A refused load exits 1 and leaves the stock system running.
#                 MODE=release then runs in the environment.
# Uses only tar, mount, pivot_root, nsenter, systemd and what util-linux ships; installs nothing. RAMDIR, PROCDIR,
# RUNDIR, ENVDIR, BOOTDIR, POLL_SECONDS and KILLCMD are for tests. The RAM root holds a copy of the root file system
# only (not /boot or the EFI partition).
mode=${MODE:-start}
ram=${RAMDIR:-/ram}
procdir=${PROCDIR:-/proc}
rundir=${RUNDIR:-/run}
envdir=${ENVDIR:-/etc/v2v-bm}
killcmd=${KILLCMD:-kill}
state=$rundir/v2v-bm-pivot.state
drivefile=$rundir/v2v-bm-boot-drive

# boot_drive prints the name of the drive the stock image booted from (the parent of the device mounted on /), found
# inside the OS because the API names no boot drive (S-354), records it in $drivefile and sets drive to it.
boot_drive() {
	local src
	src=$(findmnt -n -o SOURCE /)
	case $src in
	/dev/*) ;;
	*)
		echo "bm-ram: the root is mounted from '$src', not a drive; cannot tell the boot drive" >&2
		exit 1
		;;
	esac
	drive=$(lsblk -ndo PKNAME "$src")
	if [ -z "$drive" ] || [ "$(printf '%s\n' "$drive" | wc -l)" -ne 1 ]; then
		echo "bm-ram: cannot find the one drive that holds $src" >&2
		exit 1
	fi
	printf '/dev/%s\n' "$drive" >"$drivefile"
	echo "boot-drive=/dev/$drive"
}

# copy_root copies the root file system into a RAM disk at $ram, with its labels, and drops every line that mounts a
# drive from the copy's fstab.
copy_root() {
	mkdir -p "$ram"
	mount -t tmpfs -o size=75% tmpfs "$ram"
	# --selinux: without it every file loses its label and sshd fails under Enforcing (S-354).
	# GNU tar exits 1 when "some files differed", such as /sys entries that change as it reads them; that is not a failed
	# copy. Exit 2 and above is (#406).
	local -a rcs
	set +e
	tar -C / --one-file-system --warning=no-file-changed --xattrs --xattrs-include='*' --acls --selinux -cf - . |
		tar -C "$ram" --xattrs --xattrs-include='*' --acls --selinux -xpf -
	rcs=("${PIPESTATUS[@]}")
	set -e
	if [ "${rcs[0]}" -gt 1 ] || [ "${rcs[1]}" -gt 1 ]; then
		echo "bm-ram: copying the root failed (tar exit ${rcs[0]} and ${rcs[1]})" >&2
		exit 1
	fi
	for f in usr/sbin/sshd usr/lib/systemd/systemd; do
		if [ ! -e "$ram/$f" ]; then
			echo "bm-ram: the copy has no $f; the root was not run from RAM" >&2
			exit 1
		fi
	done
	mkdir -p "$ram/dev" "$ram/proc" "$ram/sys" "$ram/run" "$ram/oldroot"
	# systemd would mount /boot again from this fstab and hold the drive (S-354).
	local fstab=$ram/etc/fstab keep
	keep=$(mktemp)
	grep -Ev '^[[:space:]]*(UUID=|LABEL=|PARTUUID=|PARTLABEL=|/dev/)' "$fstab" >"$keep" || true
	cat "$keep" >"$fstab"
	unlink "$keep"
}

start() {
	# Until the pivot is launched, any way out but success leaves "failed", so bm-start.sh stops at once instead of
	# waiting for a state that never comes (#406). The reason is the last lines of this script's own output.
	trap 'rc=$?; if [ "$rc" -ne 0 ]; then echo "bm-ram: the start failed before the pivot (exit $rc)" >&2; echo failed >"$state"; fi' EXIT
	boot_drive
	: >"$state"
	systemctl list-units --type=service --state=running --plain --no-legend | awk '{print $1}' >"$rundir/v2v-bm-services"
	copy_root

	cat >"$rundir/v2v-bm-pivot.sh" <<'PIVOT'
set -u
cd "$RAMDIR"
mount --make-rprivate / || true
for m in /dev /proc /sys /run; do
	# -n: do not write /etc/mtab. A warning here is not fatal (S-286); the pivot goes on.
	mount -n --move "$m" "$RAMDIR$m" || echo "bm-ram: warning moving $m" >&2
done
if ! pivot_root . oldroot; then
	echo failed >"$STATE"
	exit 1
fi
cd /
systemctl daemon-reexec || true
core="systemd-journald.service systemd-udevd.service dbus.service dbus-broker.service systemd-logind.service NetworkManager.service systemd-networkd.service ssh.service sshd.service"
for u in $core; do
	if grep -qx "$u" "$SERVICES"; then
		systemctl restart "$u" || echo "bm-ram: warning restarting $u" >&2
	fi
done
while read -r u; do
	case " $core auditd.service " in *" $u "*) continue ;; esac
	systemctl restart "$u" || echo "bm-ram: warning restarting $u" >&2
done <"$SERVICES"
echo ok >"$STATE"
PIVOT
	# From here the pivot script owns the state file; ending the SSH session must not write "failed" over its "ok".
	trap - EXIT
	# Detached, so ending the SSH session that started it does not stop it.
	RAMDIR=$ram STATE=$state SERVICES=$rundir/v2v-bm-services setsid nohup bash "$rundir/v2v-bm-pivot.sh" >"$rundir/v2v-bm-pivot.log" 2>&1 &
	local i=0 limit=${POLL_SECONDS:-120}
	while [ ! -s "$state" ] && [ "$i" -lt "$limit" ]; do
		sleep 1
		i=$((i + 1))
	done
	if [ "$(cat "$state" 2>/dev/null)" != ok ]; then
		echo "bm-ram: the pivot did not finish; see $rundir/v2v-bm-pivot.log" >&2
		exit 1
	fi
	echo "bm-ram: pivoted"
}

# in_env, in the tool's environment after a kexec (where /run is new and the drive may have another name), finds the
# boot drive by the serial number MODE=kexec kept, and records it as start would have.
in_env() {
	local serial name s found=""
	serial=$(cat "$envdir/boot-serial")
	while read -r name s; do
		if [ "$s" = "$serial" ]; then
			if [ -n "$found" ]; then
				echo "bm-ram: two drives have the serial number $serial" >&2
				exit 1
			fi
			found=$name
		fi
	done < <(lsblk -dn -o NAME,SERIAL)
	if [ -z "$found" ]; then
		echo "bm-ram: no drive has the boot drive's serial number $serial" >&2
		exit 1
	fi
	printf '/dev/%s\n' "$found" >"$drivefile"
	echo ok >"$state"
}

# kexec_env makes the RAM copy of the root the tool's environment and starts it with the server's own kernel (D141 to
# D146). The copy, the image and the move's public key are only ever in RAM; the private key never leaves the worker.
kexec_env() {
	local agent=${AGENT:-/var/lib/v2v-agent/v2v-agent} kernel home keys serial img=$rundir/v2v-env.img f keep
	case ${MARKER:-} in '' | *[!0-9a-f]*)
		echo "bm-ram: MARKER must be lower-case hex" >&2
		exit 1
		;;
	esac
	kernel=${BOOTDIR:-/boot}/vmlinuz-$(uname -r)
	if [ ! -r "$kernel" ]; then
		echo "bm-ram: the running kernel's file $kernel is missing" >&2
		exit 1
	fi
	home=$(getent passwd "${LOGIN:-}" | cut -d: -f6 || true)
	boot_drive
	serial=$(lsblk -ndo SERIAL "/dev/$drive")
	if [ -z "$serial" ]; then
		echo "bm-ram: the boot drive /dev/$drive has no serial number to find it by after the kexec" >&2
		exit 1
	fi
	copy_root
	# The agent runs from its folder only before the kexec; the environment gets its own copy and its own marks.
	rm -rf "$ram/var/lib/v2v-agent"
	keys=$ram$home/.ssh/authorized_keys
	if [ -z "$home" ] || [ ! -s "$keys" ]; then
		echo "bm-ram: the login user '${LOGIN:-}' has no SSH key to give root in the environment" >&2
		exit 1
	fi
	# Root logs in with the move's key, so the agent and the drive forwards run as root (#360). cloud-init's root
	# entry (a command that refuses the login) is replaced.
	mkdir -p "$ram/root/.ssh"
	chmod 0700 "$ram/root/.ssh"
	cat "$keys" >"$ram/root/.ssh/authorized_keys"
	chmod 0600 "$ram/root/.ssh/authorized_keys"
	# sshd takes the first value it reads, and the stock files say no; they are dropped and ours goes first.
	keep=$(mktemp)
	for f in "$ram/etc/ssh/sshd_config" "$ram"/etc/ssh/sshd_config.d/*.conf; do
		[ -e "$f" ] || continue
		grep -iv '^[[:space:]]*PermitRootLogin' "$f" >"$keep" || true
		cat "$keep" >"$f"
	done
	{
		echo "PermitRootLogin prohibit-password"
		cat "$ram/etc/ssh/sshd_config"
	} >"$keep"
	cat "$keep" >"$ram/etc/ssh/sshd_config"
	unlink "$keep"
	# The environment is not a new instance; cloud-init would only slow its start.
	if [ -d "$ram/etc/cloud" ]; then : >"$ram/etc/cloud/cloud-init.disabled"; fi
	mkdir -p "$ram/etc/v2v-bm"
	printf '%s\n' "$serial" >"$ram/etc/v2v-bm/boot-serial"

	"$agent" image "$ram" "$img"
	umount "$ram"
	"$agent" kexec-load "$kernel" "$img" "$MARKER"
	# Detached, after a pause, so this SSH session can report. systemd stops the services and unmounts the drive first;
	# if it will not, the agent starts the kernel after a sync.
	cat >"$rundir/v2v-env-kexec.sh" <<KEXEC
sleep 2
systemctl kexec || { sync; "$agent" kexec-exec; }
KEXEC
	setsid nohup bash "$rundir/v2v-env-kexec.sh" >"$rundir/v2v-env-kexec.log" 2>&1 </dev/null &
	echo "bm-ram: kexec started"
}

release() {
	if [ ! -s "$state" ] && [ -s "$envdir/boot-serial" ]; then in_env; fi
	if [ "$(cat "$state" 2>/dev/null)" != ok ]; then
		echo "bm-ram: start did not finish; run MODE=start first" >&2
		exit 2
	fi
	local drive own p l ns seen=" " held pid
	drive=$(cat "$drivefile")
	own=$(readlink "$procdir/self/ns/mnt" 2>/dev/null || true)
	# Processes that still stand in the old root (login sessions, agetty, dhclient): end them.
	for p in "$procdir"/[0-9]*; do
		pid=${p##*/}
		[ "$pid" = "$$" ] && continue
		held=""
		for l in "$p/cwd" "$p/root" "$p/exe" "$p"/fd/*; do
			case $(readlink "$l" 2>/dev/null || true) in
			/oldroot | /oldroot/*) held=1 ;;
			esac
		done
		if [ -n "$held" ]; then "$killcmd" -9 "$pid" 2>/dev/null || true; fi
	done
	# Services with their own mount namespace keep a private copy of the old root's mounts.
	for p in "$procdir"/[0-9]*; do
		ns=$(readlink "$p/ns/mnt" 2>/dev/null || true)
		case "$seen" in *" $ns "*) continue ;; esac
		if [ -z "$ns" ] || [ "$ns" = "$own" ]; then continue; fi
		seen="$seen$ns "
		nsenter -t "${p##*/}" -m umount -R /oldroot || true
	done
	umount -R /oldroot || true
	# A mount from the boot drive in this namespace (systemd can make one by itself) holds it too.
	local -a targets=()
	local t s
	while read -r t s; do
		case $t in /oldroot*) continue ;; esac
		if [ "$(lsblk -ndo PKNAME "$s" 2>/dev/null || true)" = "${drive#/dev/}" ]; then targets+=("$t"); fi
	done < <(findmnt -rn -o TARGET,SOURCE)
	local i
	for ((i = ${#targets[@]} - 1; i >= 0; i--)); do
		umount "${targets[i]}" || true
	done
	if ! blockdev --rereadpt "$drive"; then
		echo "bm-ram: the boot drive $drive is still held; its partition table could not be reread" >&2
		exit 3
	fi
	echo "bm-ram: ready"
}

case $mode in
start) start ;;
release) release ;;
kexec) kexec_env ;;
*)
	echo "bm-ram: MODE must be start, kexec or release" >&2
	exit 1
	;;
esac
