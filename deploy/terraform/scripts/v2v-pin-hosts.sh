#!/bin/bash
# Copied from veeam-vpc-restore@14e0e58 deploy/terraform/scripts/vvr-pin-hosts.sh; changed: v2v names, hosts and pins
# files can be overridden for tests, and an IPv4 target is pinned as it is.
# For a control VSI in a subnet with no internet. The pins file lists "name target" pairs. When the target is an IPv4
# address (used for the vCenter name) the name is pinned to it. Otherwise the target is a canonical name: the VPC's
# resolver may answer the name with an endpoint gateway that this VSI's security group does not allow, but it answers
# the canonical name with the private service address. This looks the canonical name up and pins the name to the
# result in the hosts file, between two marker lines, so a second run replaces the first. A name whose lookup fails
# keeps its earlier pin. With no pins file it does nothing.
set -euo pipefail
PINS=${V2V_PINS_FILE:-/etc/v2v-pins}
HOSTS=${V2V_HOSTS_FILE:-/etc/hosts}
[ -s "$PINS" ] || exit 0
begin="# v2v-pins begin"; end="# v2v-pins end"
new=$(mktemp); tmp=$(mktemp)
trap 'rm -f "$tmp" "$new" "$HOSTS.v2v-new"' EXIT
while read -r name target; do
  [ -n "$name" ] || continue
  if [[ "$target" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]]; then
    echo "$target $name" >> "$new"
    continue
  fi
  ips=$(getent ahostsv4 "$target" | awk '{print $1}' | sort -u) || ips=""
  if [ -z "$ips" ]; then
    echo "v2v-pin-hosts: no address for $target; $name keeps its earlier pin" >&2
    awk -v n="$name" -v b="$begin" -v e="$end" '$0==b{i=1;next} $0==e{i=0} i && $2==n' "$HOSTS" >> "$new"
    continue
  fi
  for ip in $ips; do echo "$ip $name" >> "$new"; done
done < "$PINS"
awk -v b="$begin" -v e="$end" '$0==b{skip=1;next} $0==e{skip=0;next} !skip' "$HOSTS" > "$tmp"
{ cat "$tmp"; echo "$begin"; cat "$new"; echo "$end"; } > "$HOSTS.v2v-new"
chmod 644 "$HOSTS.v2v-new"
mv "$HOSTS.v2v-new" "$HOSTS"
