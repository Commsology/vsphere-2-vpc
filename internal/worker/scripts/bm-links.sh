# bm-links.sh: says, one line each, what stands between the worker and the server's drives: "server-unreachable
# <ssh error>", "agent-stopped", "tunnel-down <drive> <last line of its log>", "nbd-down <drive>"; or "ok". Reads only.
if ! agent=$(on_server 2>"$dir/links.err" <<'SERVER'
pid=$(cat "$AGENT_DIR/agent.pid" 2>/dev/null || true)
if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then echo running; else echo stopped; fi
SERVER
); then
	echo "server-unreachable $(tail -n 1 "$dir/links.err")"
	exit 0
fi
bad=
if [ "$agent" != running ]; then
	echo agent-stopped
	bad=1
fi
for f in "$dir"/nbd-*; do
	[ -e "$f" ] || continue
	n=${f##*-}
	pidf=$dir/tunnel-$n.pid
	if ! { [ -s "$pidf" ] && kill -0 "$(cat "$pidf")" 2>/dev/null && [ -e "$dir/fwd/$n.sock" ]; }; then
		echo "tunnel-down $n $(tail -n 1 "$dir/tunnel-$n.log" 2>/dev/null || true)"
		bad=1
	fi
	nbd=$(cat "$f")
	if [ ! -e "$sysblock/${nbd##*/}/pid" ]; then
		echo "nbd-down $n"
		bad=1
	fi
done
[ -n "$bad" ] || echo ok
