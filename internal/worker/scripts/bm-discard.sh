# bm-discard.sh: has the copy agent on the server discard, on each drive in SPECS ("<drive path>=<source disk bytes>",
# one word each), the range from the source size (rounded up to 1 MiB) to the last MiB (#418). That range holds only
# the stock image's old data, and the copy never writes there, so this runs while the copy runs. It needs the agent
# file put on the server by bm-prepare.sh.
on_server "SPECS=$SPECS" <<'SERVER'
set -euo pipefail
# shellcheck disable=SC2086 # one word per drive
"$AGENT_DIR/v2v-agent" discard $SPECS
SERVER
