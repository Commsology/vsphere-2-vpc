# bm-detach.sh: flushes each attached drive and removes its device-mapper device, its qemu-nbd connection and its SSH
# forward. Safe to run again and when nothing is attached. A device still in use stops it with an error, so nothing
# is torn down under a running copy. The held-back first MiB stays on the worker, so a later attach can use it.
sync
for f in "$dir"/nbd-*; do
	[ -e "$f" ] || continue
	n=${f##*-}
	nbd=$(cat "$f")
	dm=v2v-bm-$n
	if dmsetup info "$dm" >/dev/null 2>&1; then
		blockdev --flushbufs "$devdir/mapper/$dm"
		dmsetup remove "$dm"
	fi
	rm -f "$devdir/bmd$n"
	if [ "$n" = 0 ]; then
		for l in $(losetup -j "$head" | cut -d: -f1); do losetup -d "$l"; done
	fi
	if [ -e "$sysblock/${nbd##*/}/pid" ]; then
		blockdev --flushbufs "$nbd"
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
