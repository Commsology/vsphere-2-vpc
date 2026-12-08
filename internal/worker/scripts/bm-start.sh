# bm-start.sh: runs the bare metal server from RAM with bm-ram.sh (uploaded to $dir) and lists its drives. Prints
# "release-retried" when freeing the boot drive needed its one retry, then "drive=<path> <bytes>" for the boot drive
# and for each other NVMe drive in name order. A server already running from RAM is not moved again. WAIT_TRIES,
# WAIT_SECONDS, RETRY_SECONDS, ENV_WAIT_SECONDS and SRV_CMDLINE are for tests.
# KEXEC=1 (D141 to D146): instead of the pivot, bm-ram.sh MODE=kexec starts the tool's environment, whose kernel
# command line carries MARKER. Every connection after it logs in as root. A refused load exits 1; an environment
# that does not answer with MARKER within the wait exits 4 and prints "env-not-up". A server already in an
# environment is not started again.

# wait_ssh waits for the server to answer SSH. Its options come before the shared ones, so "accept-new" (the first
# connection to a new server records its host key) wins over the strict checking every later connection gets.
wait_ssh() {
	local i=0
	until ssh "$@" "${sshopts[@]}" "$LOGIN@$SERVER" true </dev/null 2>"$dir/ssh-wait.err"; do
		i=$((i + 1))
		if [ "$i" -ge "${WAIT_TRIES:-120}" ]; then
			echo "bm-start: the server at $SERVER did not answer SSH: $(tail -n 1 "$dir/ssh-wait.err")" >&2
			exit 1
		fi
		sleep "${WAIT_SECONDS:-5}"
	done
}
pivot_state() { on_server <<<'cat "$RUN_DIR/v2v-bm-pivot.state" 2>/dev/null || true' 2>/dev/null || true; }

srv_cmdline=${SRV_CMDLINE:-/proc/cmdline}
# env_marker prints the environment marker on the server's kernel command line, or nothing on the stock system.
env_marker() { on_server "CMDLINE=$srv_cmdline" <<<'tr " " "\n" <"$CMDLINE" | sed -n "s/^v2v\.env=//p"' 2>"$dir/ssh-wait.err" || true; }

wait_ssh -o StrictHostKeyChecking=accept-new
if [ -n "${KEXEC:-}" ]; then
	case ${MARKER:-} in '' | *[!0-9a-f]*)
		echo "bm-start: MARKER must be lower-case hex" >&2
		exit 1
		;;
	esac
	if [ -z "$(env_marker)" ]; then
		put_agent
		if ! on_server MODE=kexec "RUNDIR=$srv_run" "LOGIN=$LOGIN" "MARKER=$MARKER" "AGENT=$srv_agent/v2v-agent" \
			<"$dir/bm-ram.sh" >"$dir/ram-kexec.log" 2>&1; then
			echo "bm-start: the server could not start the tool's environment: $(tail -n 5 "$dir/ram-kexec.log")" >&2
			exit 1
		fi
		LOGIN=root
		tries=0
		# A try against an address that does not answer takes the connect timeout, so the wait is also capped in time.
		deadline=$((SECONDS + ${ENV_WAIT_SECONDS:-600}))
		until [ "$(env_marker)" = "$MARKER" ]; do
			tries=$((tries + 1))
			if [ "$tries" -ge "${WAIT_TRIES:-120}" ] || [ "$SECONDS" -ge "$deadline" ]; then
				echo "bm-start: env-not-up: the tool's environment did not answer SSH as root with its marker: $(tail -n 1 "$dir/ssh-wait.err" 2>/dev/null)" >&2
				exit 4
			fi
			sleep "${WAIT_SECONDS:-5}"
		done
	fi
	LOGIN=root
elif [ "$(pivot_state)" != ok ]; then
	# The start ends its own SSH session when it restarts sshd, so its exit status says nothing; the state file does.
	# The pivot goes on detached after that session ends, so the state is polled until it is ok or failed.
	on_server MODE=start "RUNDIR=$srv_run" <"$dir/bm-ram.sh" >"$dir/ram-start.log" 2>&1 || true
	tries=0
	while :; do
		wait_ssh
		st=$(pivot_state)
		[ "$st" = ok ] && break
		tries=$((tries + 1))
		if [ "$st" = failed ] || [ "$tries" -ge "${WAIT_TRIES:-120}" ]; then
			echo "bm-start: the server did not move to RAM (state '$st'): $(tail -n 5 "$dir/ram-start.log")" >&2
			exit 1
		fi
		sleep "${WAIT_SECONDS:-5}"
	done
fi
retried=0
while :; do
	rc=0
	on_server MODE=release "RUNDIR=$srv_run" <"$dir/bm-ram.sh" >"$dir/ram-release.log" 2>&1 || rc=$?
	[ "$rc" -eq 0 ] && break
	if [ "$rc" -ne 3 ] || [ "$retried" -eq 1 ]; then
		echo "bm-start: the boot drive could not be freed (exit $rc): $(tail -n 5 "$dir/ram-release.log")" >&2
		exit 1
	fi
	retried=1
	echo release-retried
	sleep "${RETRY_SECONDS:-10}"
done
on_server <<'SERVER'
set -euo pipefail
boot=$(cat "$RUN_DIR/v2v-bm-boot-drive")
echo "drive=$boot $(blockdev --getsize64 "$boot")"
lsblk -dnb -o NAME,SIZE,TYPE | while read -r n s t; do
	case $n in nvme*) ;; *) continue ;; esac
	if [ "$t" = disk ] && [ "/dev/$n" != "$boot" ]; then echo "$n $s"; fi
done | sort -V | while read -r n s; do echo "drive=/dev/$n $s"; done
SERVER
