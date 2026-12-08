set -euo pipefail
# JOB_DIR, LOG_FILE and WAIT_S come from the control side. The job JSON arrives on stdin and goes to the receiver on its
# stdin. Prints the receiver's JSON info (certificate fingerprint and listen address) once it answers.
umask 077
bin=${READER:-/usr/local/bin/v2v-reader}
pidfile="$JOB_DIR/receiver.pid"

mkdir -p "$JOB_DIR"
chmod 700 "$JOB_DIR"
# An earlier receiver of this worker still holds the devices open: two writers on one volume would land old blocks after
# new ones, so it is killed, and the start fails if it will not die.
if [ -f "$pidfile" ]; then
	old=$(cat "$pidfile" 2>/dev/null || true)
	if [ -n "$old" ] && [ "$(cat "/proc/$old/comm" 2>/dev/null || true)" = "v2v-reader" ]; then
		kill -9 "$old" 2>/dev/null || true
		for _ in $(seq 1 30); do
			kill -0 "$old" 2>/dev/null || break
			sleep 1
		done
		if kill -0 "$old" 2>/dev/null; then
			echo "an earlier receiver (process $old) is still running" >&2
			exit 1
		fi
	fi
fi
rm -f "$JOB_DIR/receiver.sock" "$pidfile"
job=$(cat)
printf '%s' "$job" | setsid nohup "$bin" receive > "$LOG_FILE" 2>&1 &
echo $! > "$pidfile"
for _ in $(seq 1 "${WAIT_S:-30}"); do
	if out=$("$bin" ctl info < /dev/null 2>/dev/null); then
		printf '%s\n' "$out"
		exit 0
	fi
	sleep 1
done
echo "the receiver did not start; its log:" >&2
tail -n 20 "$LOG_FILE" >&2 || true
exit 1
