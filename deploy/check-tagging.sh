#!/bin/bash
# check-tagging.sh <env file>: with V2V_PRIVATE_ENDPOINTS on in the env file, checks that the control VSI resolves the
# private Global Tagging name, which v2vd uses to tag what a move makes, and reaches it on tcp 443. That name resolves
# only when the VPC has a virtual private endpoint gateway for Global Tagging (the Terraform module makes one with
# private_only), and answers only when the gateway's security group admits this VSI. It tries for up to two minutes,
# because a new gateway's name can take a minute to resolve, and warns; it never fails the install, since a move whose
# tagging fails still runs and only warns. With public endpoints it does nothing.
# V2V_CHECK_TRIES, V2V_CHECK_WAIT (seconds) and V2V_CHECK_PORT are for the tests.
set -euo pipefail
envfile=${1:?usage: check-tagging.sh <env file>}
host=tags.private.global-search-tagging.cloud.ibm.com
# the values v2vd reads as on (a Go boolean), in any case, quoted or not
grep -qiE '^V2V_PRIVATE_ENDPOINTS="?(true|1|t)"?[[:space:]]*$' "$envfile" || exit 0
tries=${V2V_CHECK_TRIES:-12}
wait=${V2V_CHECK_WAIT:-10}
port=${V2V_CHECK_PORT:-443}
warn() { echo "check-tagging: WARNING: $*" "Until this is fixed, every move leaves its resources untagged and warns." >&2; }
ips=""
for i in $(seq 1 "$tries"); do
  ips=$(getent ahostsv4 "$host" | awk '{print $1}' | sort -u | tr '\n' ' ') || ips=""
  [ -n "$ips" ] && break
  [ "$i" -lt "$tries" ] && sleep "$wait"
done
if [ -z "$ips" ]; then
  warn "$host does not resolve. The VPC needs a virtual private endpoint gateway for Global Tagging" \
    "(target crn:v1:bluemix:public:ghost-tags:global:::endpoint:$host, inbound tcp 443 from this VSI)."
  exit 0
fi
ip=${ips%% *}
# a security group that drops the connection would hang it for minutes, so it is cut at 5 seconds where timeout exists
probe() {
  local cmd=(bash -c "exec 3<>/dev/tcp/$ip/$port")
  if command -v timeout >/dev/null; then cmd=(timeout 5 "${cmd[@]}"); fi
  "${cmd[@]}" 2>/dev/null
}
if ! probe; then
  warn "$host resolves to $ips but $ip does not answer on tcp $port. Check that the endpoint gateway's security group" \
    "admits tcp $port from this VSI's security group."
  exit 0
fi
echo "check-tagging: $host resolves to $ips and answers on tcp $port"
