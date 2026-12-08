# classic-detach.sh: disconnects each attached source disk (/dev/csrc<n>, its qemu-nbd connection) and stops its SSH
# forward. Safe to run again and when nothing is attached. The agent on the rescue system is stopped by bm-agent-stop.sh.
sync
for f in "$dir"/nbd-*; do
	[ -e "$f" ] || continue
	n=${f##*-}
	nbd=$(cat "$f")
	rm -f "$devdir/csrc$n"
	if [ -e "$sysblock/${nbd##*/}/pid" ]; then
		qemu-nbd --disconnect "$nbd" >/dev/null
	fi
	rm -f "$f"
done
for p in "$dir"/tunnel-*.pid; do
	[ -e "$p" ] || continue
	n=${p##*/tunnel-}
	n=${n%.pid}
	: >"$dir/stop-$n"
	pid=$(cat "$p")
	pkill -TERM -P "$pid" 2>/dev/null || true
	kill -TERM "$pid" 2>/dev/null || true
	rm -f "$p" "$dir/fwd/$n.sock"
done
