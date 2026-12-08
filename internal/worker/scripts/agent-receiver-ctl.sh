set -euo pipefail
# VERB comes from the control side; the verb's JSON argument arrives on stdin. Prints the receiver's JSON answer.
exec "${READER:-/usr/local/bin/v2v-reader}" ctl "$VERB"
