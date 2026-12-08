# bm-prepare.sh: puts the copy agent ($dir/v2v-agent) on the server and zeroes the first and last MiB of each drive in
# DRIVES, so that no partition table on them is valid until conversion (spec 3.5, D122). It does that once per run
# from RAM: the server keeps a mark in the agent's folder (memory-backed, so a restart clears it), and a second run
# zeroes nothing, because after a copy pass that would destroy copied data.
# The worker's zeroed first MiB for the boot disk is made, as a pending file, before the server zeroes the drives, and
# kept once the server says they are prepared, also when an earlier run was cut off between the two. A head is never
# made from nothing: with no pending file, an already prepared server leaves the worker's head as it is.
put_agent
mkdir -p "$headdir"
chmod 0700 "$headdir"
out=$(on_server "DRIVES=$DRIVES" <<'SERVER'
set -euo pipefail
if [ -e "$AGENT_DIR/prepared" ]; then
	echo already-prepared
	exit 0
fi
echo zeroing
SERVER
)
if [ "$(printf '%s\n' "$out" | tail -n 1)" = zeroing ]; then
	head -c 1048576 /dev/zero >"$head.pending"
	out=$(on_server "DRIVES=$DRIVES" <<'SERVER'
set -euo pipefail
# shellcheck disable=SC2086 # one word per drive path
"$AGENT_DIR/v2v-agent" prepare $DRIVES
: >"$AGENT_DIR/prepared"
echo prepared
SERVER
)
fi
result=$(printf '%s\n' "$out" | tail -n 1)
echo "$result"
if [ -e "$head.pending" ] && { [ "$result" = prepared ] || [ "$result" = already-prepared ]; }; then
	rm -f "$headdir/head-written"
	mv -f "$head.pending" "$head"
fi
