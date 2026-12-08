# bm-agent-stop.sh: stops the copy agent on the server; it flushes and closes the drives as it ends. Safe to run again.
# WAIT_SECONDS is for tests.
on_server "WAIT=${WAIT_SECONDS:-60}" <<'SERVER'
set -euo pipefail
pid=$(cat "$AGENT_DIR/agent.pid" 2>/dev/null || true)
if [ -z "$pid" ] || ! kill -0 "$pid" 2>/dev/null; then exit 0; fi
kill -TERM "$pid"
for _ in $(seq 1 "$WAIT"); do
	if ! kill -0 "$pid" 2>/dev/null; then
		rm -f "$AGENT_DIR/agent.pid"
		exit 0
	fi
	sleep 1
done
echo "the copy agent did not stop" >&2
exit 1
SERVER
