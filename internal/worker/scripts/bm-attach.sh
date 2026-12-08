# bm-attach.sh: makes each server drive in DRIVES ("<drive number>=<path on the server>", drive 0 the boot drive) the
# worker's /dev/bmd<drive number>, and prints "attached bmd<n>" for each. Run again, it keeps what is attached.
#   1. The copy agent serves each drive on a root-only socket in the agent's folder; started if it is not running.
#   2. One SSH forward per drive, from $dir/fwd/<n>.sock to that socket, each in a loop that reconnects when the
#      connection drops, until DetachDrives stops it.
#   3. qemu-nbd connects /dev/nbdN to the forward. It retries a lost connection for RECONNECT_SECONDS (default 30)
#      and only then fails the reads and writes, so a short drop is not an error. The forward notices a lost server after
#      60 s (ServerAliveInterval 15 x 4, bm-ssh.sh), so a lost server fails the copy after about 90 s (D201, #477).
#   Throughput (#409): the forward prefers AES-GCM (faster than ChaCha20 where the CPU has AES instructions), without
#   compression; /dev/nbdN takes requests as large as its kernel allows, set before the device-mapper device is built
#   on it because that device copies the limit when it is made; both read ahead 4 MiB (8192 sectors). Over a link with
#   about 1 ms round trip, few small requests in flight cap a copy near 30 to 50 MB/s, and large ones lift it.
#   4. A device-mapper device over /dev/nbdN. For the boot drive the first MiB (2048 sectors) comes from $head, a
#      file on the worker's own disk, until WriteHead: the copy's writes there never reach the server (spec 3.5).
# TUNNEL_RETRY_SECONDS and WAIT_SECONDS are for tests.
if [ ! -s "$head" ]; then
	echo "bm-attach: the held-back first MiB of the boot disk ($head) is missing; the server's drives must be prepared again and copied in full" >&2
	exit 1
fi
mkdir -p "$dir/fwd"
chmod 0700 "$dir/fwd"

args=""
for spec in $DRIVES; do
	n=${spec%%=*} path=${spec#*=}
	case $n in '' | *[!0-9]*)
		echo "bm-attach: bad drive $spec" >&2
		exit 1
		;;
	esac
	if [ "$n" = 0 ]; then flag=--boot; else flag=--data; fi
	args+=" $flag $path=$srv_agent/${path##*/}.sock"
done

on_server "ARGS=$args" <<'SERVER'
set -euo pipefail
pidf=$AGENT_DIR/agent.pid
if [ -s "$pidf" ] && kill -0 "$(cat "$pidf")" 2>/dev/null; then exit 0; fi
socks=()
for a in $ARGS; do case $a in *=*) socks+=("${a#*=}") ;; esac; done
rm -f "${socks[@]}"
cd /
# shellcheck disable=SC2086 # the flags are one word each
setsid nohup "$AGENT_DIR/v2v-agent" serve $ARGS >>"$AGENT_DIR/agent.log" 2>&1 </dev/null &
echo $! >"$pidf"
for _ in $(seq 1 30); do
	up=1
	for s in "${socks[@]}"; do [ -e "$s" ] || up=; done
	[ -n "$up" ] && exit 0
	sleep 1
done
echo "the copy agent did not open its sockets: $(tail -n 3 "$AGENT_DIR/agent.log")" >&2
exit 1
SERVER

{
	declare -p sshopts
	cat <<'TUNNEL'
n=$1 lsock=$2 remote=$3 target=$4 stop=$5
while [ ! -e "$stop" ]; do
	rm -f "$lsock"
	ssh "${sshopts[@]}" -c aes128-gcm@openssh.com,chacha20-poly1305@openssh.com -N -o ExitOnForwardFailure=yes -o StreamLocalBindMask=0177 -L "$lsock:$remote" "$target" </dev/null
	echo "ssh for drive $n ended with status $? at $(date -u +%Y-%m-%dT%H:%M:%SZ)"
	[ -e "$stop" ] || sleep "${TUNNEL_RETRY_SECONDS:-5}"
done
TUNNEL
} >"$dir/tunnel.sh"

modprobe nbd
for spec in $DRIVES; do
	n=${spec%%=*} path=${spec#*=}
	sock=$dir/fwd/$n.sock
	pidf=$dir/tunnel-$n.pid
	if ! { [ -s "$pidf" ] && kill -0 "$(cat "$pidf")" 2>/dev/null; }; then
		rm -f "$dir/stop-$n"
		TUNNEL_RETRY_SECONDS=${TUNNEL_RETRY_SECONDS:-5} setsid nohup bash "$dir/tunnel.sh" "$n" "$sock" \
			"$srv_agent/${path##*/}.sock" "$LOGIN@$SERVER" "$dir/stop-$n" >>"$dir/tunnel-$n.log" 2>&1 </dev/null &
		echo $! >"$pidf"
	fi
	i=0
	until [ -e "$sock" ]; do
		i=$((i + 1))
		if [ "$i" -ge "${WAIT_SECONDS:-30}" ]; then
			echo "bm-attach: the SSH forward for drive $n did not come up: $(tail -n 3 "$dir/tunnel-$n.log")" >&2
			exit 1
		fi
		sleep 1
	done

	nbdf=$dir/nbd-$n
	nbd=""
	if [ -s "$nbdf" ]; then
		nbd=$(cat "$nbdf")
		if [ ! -e "$sysblock/${nbd##*/}/pid" ]; then
			echo "bm-attach: drive $n's network block device $nbd is no longer connected; detach the drives and attach them again" >&2
			exit 1
		fi
	else
		for c in "$sysblock"/nbd*; do
			[ -e "$c/pid" ] && continue
			nbd=$devdir/${c##*/}
			break
		done
		if [ -z "$nbd" ]; then
			echo "bm-attach: no free network block device on the worker" >&2
			exit 1
		fi
		qemu-nbd --connect="$nbd" --image-opts \
			"driver=raw,file.driver=nbd,file.server.type=unix,file.server.path=$sock,file.export=${path##*/},file.reconnect-delay=${RECONNECT_SECONDS:-30}"
		echo "$nbd" >"$nbdf"
		q=$sysblock/${nbd##*/}/queue
		if ! cat "$q/max_hw_sectors_kb" >"$q/max_sectors_kb"; then
			echo "bm-attach: could not raise the request size of $nbd; the copy will be slower" >&2
		fi
		blockdev --setra 8192 "$nbd"
	fi

	dm=v2v-bm-$n
	if ! dmsetup info "$dm" >/dev/null 2>&1; then
		size=$(blockdev --getsz "$nbd")
		if [ "$n" = 0 ] && [ ! -e "$headdir/head-written" ]; then
			if [ "$size" -le 4096 ]; then
				echo "bm-attach: the boot drive is only $size sectors" >&2
				exit 1
			fi
			loop=$(losetup -j "$head" | cut -d: -f1 | head -n 1 || true)
			[ -n "$loop" ] || loop=$(losetup --find --show "$head")
			printf '0 2048 linear %s 0\n2048 %s linear %s 2048\n' "$loop" "$((size - 2048))" "$nbd" | dmsetup create "$dm"
		else
			printf '0 %s linear %s 0\n' "$size" "$nbd" | dmsetup create "$dm"
		fi
		blockdev --setra 8192 "$devdir/mapper/$dm"
	fi
	ln -sfn "$devdir/mapper/$dm" "$devdir/bmd$n"
	echo "attached bmd$n"
done
