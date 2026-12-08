set -euo pipefail
# bm-key.sh: standard input is the move's private SSH key. It is written to the worker's memory-backed folder for the
# bare metal server (never to a disk, a command line or the environment), and the server's host key is forgotten: the
# server is new or reinitialized, so bm-start.sh learns its key at the first connection. V2V_BM_DIR is for tests.
umask 077
dir=${V2V_BM_DIR:-/run/v2v-bm}
mkdir -p "$dir"
chmod 0700 "$dir"
fstype=$(findmnt -n -o FSTYPE --target "$dir")
if [ "$fstype" != tmpfs ]; then
	echo "$dir is not on a tmpfs on this worker (it is '$fstype'), so the SSH key is not written" >&2
	exit 1
fi
cat >"$dir/id.new"
chmod 0600 "$dir/id.new"
mv -f "$dir/id.new" "$dir/id"
: >"$dir/known_hosts"
