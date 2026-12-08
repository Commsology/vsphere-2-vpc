#!/bin/bash
# Copied from veeam-vpc-restore@14e0e58 deploy/terraform/scripts/vvr-first-boot.sh; changed: v2vd names, data volume label
# v2vdata, two programs fetched (v2v is optional), and v2vd starts only when v2v-ready.sh passes.
# Runs once, from cloud-init, on the control VSI: prepares the data volume, fetches v2vd (and v2v) from the bucket with
# the VSI's trusted profile (no key on the VSI), and installs the service. Settings come from /etc/v2v-install.conf:
# COS_ENDPOINT, BUCKET, V2VD_KEY, V2VD_SHA256, V2V_KEY, V2V_SHA256 (the last two empty when v2v is not wanted),
# PROFILE_ID and DATA_GB.
set -euo pipefail
. /etc/v2v-install.conf
log() { echo "$(date -u +%FT%TZ) $*"; }

/usr/local/sbin/v2v-pin-hosts

log "waiting for the data volume ($DATA_GB GiB)"
dev=""
for _ in $(seq 1 60); do
  # A whole disk of the right size that has no partitions (so it is not the boot disk) and either no file system
  # (a new volume) or the label v2vdata (a volume from an earlier control VSI, which keeps its records).
  for cand in $(lsblk -dnbo NAME,SIZE,TYPE | awk -v s=$((DATA_GB * 1073741824)) '$3 == "disk" && $2 == s { print "/dev/" $1 }'); do
    [ "$(lsblk -no NAME "$cand" | wc -l)" = 1 ] || continue
    fs=$(blkid -o value -s TYPE "$cand" || true)
    label=$(blkid -o value -s LABEL "$cand" || true)
    if [ -z "$fs" ]; then
      mkfs.ext4 -q -L v2vdata "$cand"
      dev=$cand
    elif [ "$label" = v2vdata ]; then
      dev=$cand
    fi
    [ -n "$dev" ] && break
  done
  [ -n "$dev" ] && break
  sleep 5
done
[ -n "$dev" ] || { log "no new or v2vdata-labelled $DATA_GB GiB disk appeared"; exit 1; }
mkdir -p /var/lib/v2vd
echo 'LABEL=v2vdata /var/lib/v2vd ext4 defaults,nofail 0 2' >> /etc/fstab
mount /var/lib/v2vd
id v2vd >/dev/null 2>&1 || useradd --system --home-dir /var/lib/v2vd --shell /usr/sbin/nologin v2vd
chown v2vd:v2vd /var/lib/v2vd
chmod 700 /var/lib/v2vd
log "data volume $dev mounted at /var/lib/v2vd"

# v2vd's environment file lives on the data volume, so a replaced control VSI finds the credentials it was given. It
# is in /var/lib/v2vd/etc, a folder owned by root that the v2vd user can read but not write, so no root write to it can
# be redirected. A data volume of the earlier layout gives its credentials, and its old file, in the v2vd user's own
# folder, is then unlinked.
/usr/local/sbin/v2v-write-env /etc/v2vd-settings.env /var/lib/v2vd/etc/v2vd.env /etc/v2vd.env /var/lib/v2vd/v2vd.env
for f in /var/lib/v2vd/v2vd.env /var/lib/v2vd/sources.yaml; do
  if [ -e "$f" ] || [ -L "$f" ]; then unlink "$f"; fi
done
log "/etc/v2vd.env is a link to /var/lib/v2vd/etc/v2vd.env on the data volume"

# The sources file lives beside it, and /etc/v2vd-sources.yaml links to it. With no sources in Terraform, a sources
# file and link from an earlier control VSI are dropped.
if [ -f /etc/v2vd-sources.tf.yaml ]; then
  python3 /usr/local/sbin/v2v-safe-write copy /var/lib/v2vd/etc/sources.yaml root 0644 /etc/v2vd-sources.tf.yaml
  ln -sfn /var/lib/v2vd/etc/sources.yaml /etc/v2vd-sources.yaml
  log "/etc/v2vd-sources.yaml is a link to /var/lib/v2vd/etc/sources.yaml on the data volume"
else
  for f in /var/lib/v2vd/etc/sources.yaml /etc/v2vd-sources.yaml; do
    if [ -e "$f" ] || [ -L "$f" ]; then unlink "$f"; fi
  done
fi

json() { python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])'; }
meta=http://169.254.169.254

# fetch_and_install <program> <bucket key> <sha256>: downloads with the trusted profile's token, checks the SHA-256,
# and only then installs the file.
fetch_and_install() {
  local prog=$1 key=$2 sha=$3 file=/tmp/$1.download fetched=""
  for attempt in $(seq 1 40); do
    # The trusted profile's policy can take a minute to take effect, so a refusal is retried.
    if idtoken=$(curl -fsS -m 30 -X PUT "$meta/instance_identity/v1/token?version=2022-03-01" -H 'Metadata-Flavor: ibm' -H 'Content-Type: application/json' -d '{"expires_in":300}' | json) &&
       iam=$(curl -fsS -m 30 -X POST "$meta/instance_identity/v1/iam_token?version=2022-03-01" -H "Authorization: Bearer $idtoken" -H 'Content-Type: application/json' -d "{\"trusted_profile\":{\"id\":\"$PROFILE_ID\"}}" | json) &&
       curl -fsS --connect-timeout 10 -m 900 -H "Authorization: Bearer $iam" "https://$COS_ENDPOINT/$BUCKET/$key" -o "$file"; then
      fetched=yes
      break
    fi
    log "$prog not fetched yet (attempt $attempt), retrying"
    sleep 15
  done
  [ -n "$fetched" ] || { log "could not fetch $prog from $COS_ENDPOINT/$BUCKET/$key"; exit 1; }
  echo "$sha  $file" | sha256sum -c --status || { log "$prog checksum does not match"; exit 1; }
  install -m 0755 "$file" "/usr/local/bin/$prog"
  shred -u "$file" 2>/dev/null || true
  log "$prog installed ($sha)"
}

fetch_and_install v2vd "$V2VD_KEY" "$V2VD_SHA256"
if [ -n "${V2V_KEY:-}" ]; then
  fetch_and_install v2v "$V2V_KEY" "$V2V_SHA256"
fi

# With private_only, log whether the private tagging name resolves through the module's endpoint gateway.
/usr/local/sbin/v2v-check-tagging /etc/v2vd.env || true

systemctl daemon-reload
systemctl enable v2vd.service
if missing=$(/usr/local/sbin/v2v-ready.sh /etc/v2vd.env); then
  systemctl start v2vd.service
  log "v2vd.service started: the data volume already held every login the settings need."
else
  log "v2vd.service enabled. $missing. It starts when v2v-set-credentials has been given them."
fi
