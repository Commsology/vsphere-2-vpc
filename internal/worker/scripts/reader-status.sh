set -euo pipefail
# STATUS_FILE comes from the control side. Prints the reader's JSON status, or nothing if it has not written one yet.
if [ -f "$STATUS_FILE" ]; then cat "$STATUS_FILE"; fi
