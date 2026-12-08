set -euo pipefail
# STATUS_FILE, LOG_FILE and DEVICE come from the control side. The Job JSON, which holds the ticket token,
# arrives on stdin and goes to the reader on its stdin: never into argv or a file.
umask 077
proc=${PROC:-/proc}
wait_s=${KILL_WAIT:-30}
reader_bin=${READER:-/usr/local/bin/v2v-reader}
dev=$(readlink -f "$DEVICE")

# holders prints every v2v-reader process that has the device open. An earlier reader the control side took
# as dead may still be writing it (its status file could not be written, or it was paused): two readers on
# one device would let old blocks land after new ones.
holders() {
	local pid fd
	for pid in $(pgrep -x v2v-reader || true); do
		for fd in "$proc/$pid"/fd/*; do
			if [ "$(readlink -f "$fd" 2>/dev/null || true)" = "$dev" ]; then
				echo "$pid"
				break
			fi
		done
	done
}

old=$(holders)
if [ -n "$old" ]; then
	for pid in $old; do
		kill -9 "$pid" 2>/dev/null || true
	done
	for _ in $(seq 1 "$wait_s"); do
		[ -z "$(holders)" ] && break
		sleep 1
	done
	if [ -n "$(holders)" ]; then
		echo "an earlier v2v-reader still has $DEVICE open after $wait_s s: $(holders | tr '\n' ' ')" >&2
		exit 1
	fi
fi

mkdir -p "$(dirname "$STATUS_FILE")"
rm -f "$STATUS_FILE"
job=$(cat)
# printf is a shell builtin, so the job is not in any process's argv. setsid nohup detaches the
# reader so a dropped SSH connection does not stop a copy that takes hours. The default reader is
# /usr/local/bin/v2v-reader.
printf '%s' "$job" | setsid nohup "$reader_bin" > "$LOG_FILE" 2>&1 &
echo started
