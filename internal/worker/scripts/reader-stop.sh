set -euo pipefail
# reader-stop.sh: ends every v2v-reader that still has one of DEVICES open, and waits until none has, so the devices
# can be removed. DEVICES (space-separated paths) comes from the control side. A reader that does not die within
# KILL_WAIT seconds fails the script, so nothing is torn down under a reader still writing.
proc=${PROC:-/proc}
wait_s=${KILL_WAIT:-30}

# holders prints every v2v-reader process that has the device $1 open.
holders() {
	local pid fd
	for pid in $(pgrep -x v2v-reader || true); do
		for fd in "$proc/$pid"/fd/*; do
			if [ "$(readlink -f "$fd" 2>/dev/null || true)" = "$1" ]; then
				echo "$pid"
				break
			fi
		done
	done
}

for d in $DEVICES; do
	dev=$(readlink -f "$d")
	for pid in $(holders "$dev"); do
		kill -9 "$pid" 2>/dev/null || true
	done
	for _ in $(seq 1 "$wait_s"); do
		[ -z "$(holders "$dev")" ] && break
		sleep 1
	done
	if [ -n "$(holders "$dev")" ]; then
		echo "a v2v-reader still has $d open after $wait_s s: $(holders "$dev" | tr '\n' ' ')" >&2
		exit 1
	fi
done
echo stopped
