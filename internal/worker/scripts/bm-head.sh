# bm-head.sh: the first write of conversion (spec 3.6 step 6). It lets the copy agent write the boot drive's first
# MiB (SIGUSR1, then waits for the agent to say so, because the agent sets the flag a moment after the signal), copies
# the held-back MiB from the worker onto the drive, and makes /dev/bmd0 the drive alone, so every later read and write
# goes to the server. Then it moves the backup GPT to the end of the drive (sgdisk -e). Run again after the head is
# written, it only repeats the last step. A boot disk with no GPT is refused before sgdisk touches it.
# WAIT_SECONDS is for tests.
if [ ! -e "$headdir/head-written" ]; then
	nbd=$(cat "$dir/nbd-0")
	loop=$(losetup -j "$head" | cut -d: -f1 | head -n 1 || true)
	if [ -z "$loop" ] || ! dmsetup info v2v-bm-0 >/dev/null 2>&1; then
		echo "bm-head: the boot drive is not attached" >&2
		exit 1
	fi
	on_server "WAIT=${WAIT_SECONDS:-30}" <<'SERVER'
set -euo pipefail
pid=$(cat "$AGENT_DIR/agent.pid")
if ! kill -0 "$pid" 2>/dev/null; then
	echo "the copy agent is not running" >&2
	exit 1
fi
kill -USR1 "$pid"
for _ in $(seq 1 "$WAIT"); do
	if grep -q 'boot drive unlocked' "$AGENT_DIR/agent.log"; then exit 0; fi
	sleep 1
done
echo "the copy agent did not confirm that the boot drive's first MiB may be written" >&2
exit 1
SERVER
	sync
	blockdev --flushbufs "$devdir/mapper/v2v-bm-0"
	blockdev --flushbufs "$loop"
	dd if="$loop" of="$nbd" bs=1048576 count=1 iflag=direct oflag=direct conv=fsync,notrunc status=none
	size=$(blockdev --getsz "$nbd")
	dmsetup suspend v2v-bm-0
	printf '0 %s linear %s 0\n' "$size" "$nbd" | dmsetup reload v2v-bm-0
	dmsetup resume v2v-bm-0
	losetup -d "$loop"
	: >"$headdir/head-written"
fi
blockdev --flushbufs "$devdir/bmd0"
pt=$(blkid -p -o value -s PTTYPE "$devdir/bmd0" || true)
if [ "$pt" != gpt ]; then
	echo "bm-head: the boot disk has no GPT partition table (found '$pt'); only a UEFI guest can boot on bare metal" >&2
	exit 1
fi
sgdisk -e "$devdir/bmd0" >/dev/null
sync
