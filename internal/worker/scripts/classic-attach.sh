# classic-attach.sh: makes each disk in DRIVES ("<number>=<device path in the rescue system>") the worker's /dev/csrc<number>,
# read-only, and prints "attached csrc<number>" for each. Run again, it keeps what is attached.
#   1. The copy agent serves each disk read-only (--ro) on a root-only socket in the agent's folder; started if it is not running.
#   2. One SSH forward per disk, from $dir/fwd/<n>.sock to that socket, each in a loop that reconnects when the connection
#      drops, until classic-detach.sh stops it.
#   3. qemu-nbd --read-only connects /dev/nbdN to the forward, and /dev/csrc<n> is a link to it. There is no device-mapper
#      layer and no held-back first MiB: nothing is ever written to the source.
# TUNNEL_RETRY_SECONDS, RECONNECT_SECONDS and WAIT_SECONDS are for tests.
mkdir -p "$dir/fwd"
chmod 0700 "$dir/fwd"

args=""
for spec in $DRIVES; do
	n=${spec%%=*} path=${spec#*=}
	case $n in '' | *[!0-9]*)
		echo "classic-attach: bad drive $spec" >&2
		exit 1
		;;
	esac
	args+=" --ro $path=$srv_agent/${path##*/}.sock"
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
			echo "classic-attach: the SSH forward for drive $n did not come up: $(tail -n 3 "$dir/tunnel-$n.log")" >&2
			exit 1
		fi
		sleep 1
	done

	nbdf=$dir/nbd-$n
	nbd=""
	if [ -s "$nbdf" ]; then
		nbd=$(cat "$nbdf")
		if [ ! -e "$sysblock/${nbd##*/}/pid" ]; then
			echo "classic-attach: drive $n's network block device $nbd is no longer connected; detach the drives and attach them again" >&2
			exit 1
		fi
	else
		for c in "$sysblock"/nbd*; do
			[ -e "$c/pid" ] && continue
			nbd=$devdir/${c##*/}
			break
		done
		if [ -z "$nbd" ]; then
			echo "classic-attach: no free network block device on the worker" >&2
			exit 1
		fi
		qemu-nbd --read-only --connect="$nbd" --image-opts \
			"driver=raw,file.driver=nbd,file.server.type=unix,file.server.path=$sock,file.export=${path##*/},file.reconnect-delay=${RECONNECT_SECONDS:-30}"
		echo "$nbd" >"$nbdf"
		q=$sysblock/${nbd##*/}/queue
		if ! cat "$q/max_hw_sectors_kb" >"$q/max_sectors_kb"; then
			echo "classic-attach: could not raise the request size of $nbd; the copy will be slower" >&2
		fi
		blockdev --setra 8192 "$nbd"
	fi
	ln -sfn "$nbd" "$devdir/csrc$n"
	echo "attached csrc$n"
done
