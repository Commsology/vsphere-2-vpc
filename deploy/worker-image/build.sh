#!/usr/bin/env bash
# Builds the prebuilt worker image <prefix>-worker-image, for V2V_WORKER_IMAGE.
#
#   build.sh --region R --resource-group RG --zone Z --subnet S --vpc V --ssh-key K --name-prefix P --tag T
#            [--virtio-win-url U] [--cryptsetup-url U] [--timeout-minutes 40]
#
# Run it on your laptop with ibmcloud installed and its vpc-infrastructure plugin, and the IBM Cloud API key in
# IBMCLOUD_API_KEY (or IC_API_KEY). The script uses a private CLI home, a temporary folder removed on exit: it logs in
# there from the key, targets the region and resource group there, and checks the target. Your own CLI login and target
# are never changed. The key is read from the environment only; it is never printed or put on a command line.
# The subnet needs internet access (a public gateway) or a package mirror, because the build installs packages and
# downloads the virtio-win ISO and the cryptsetup release (--virtio-win-url and --cryptsetup-url take mirrors; both
# downloads are checked against pinned SHA-256 sums).
#
# It creates the VSI <P>-worker-build from the newest stock Ubuntu 24.04 minimal image. The build file
# (build.yaml.tftpl, beside this script) installs everything a worker needs, checks it, and powers the VSI off. The
# script then makes the image from the VSI's boot volume and deletes the VSI, but only once the image is available. If
# the VSI does not stop in time, the script exits 1 and names the VSI; delete it yourself.
set -euo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
POLL_SECONDS=20
DEFAULT_VIRTIO_URL=https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso
DEFAULT_CRYPTSETUP_URL=https://cdn.kernel.org/pub/linux/utils/cryptsetup/v2.8/cryptsetup-2.8.9.tar.xz

usage() {
  echo "usage: build.sh --region R --resource-group RG --zone Z --subnet S --vpc V --ssh-key K --name-prefix P --tag T [--virtio-win-url U] [--cryptsetup-url U] [--timeout-minutes 40]" >&2
  exit 2
}

REGION= RG= ZONE= SUBNET= VPC= KEY= PREFIX= TAG= VIRTIO_URL=$DEFAULT_VIRTIO_URL CRYPTSETUP_URL=$DEFAULT_CRYPTSETUP_URL TIMEOUT_MIN=40
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || usage
  case "$1" in
    --region) REGION=$2 ;;
    --resource-group) RG=$2 ;;
    --zone) ZONE=$2 ;;
    --subnet) SUBNET=$2 ;;
    --vpc) VPC=$2 ;;
    --ssh-key) KEY=$2 ;;
    --name-prefix) PREFIX=$2 ;;
    --tag) TAG=$2 ;;
    --virtio-win-url) VIRTIO_URL=$2 ;;
    --cryptsetup-url) CRYPTSETUP_URL=$2 ;;
    --timeout-minutes) TIMEOUT_MIN=$2 ;;
    *) usage ;;
  esac
  shift 2
done
for v in REGION RG ZONE SUBNET VPC KEY PREFIX TAG; do
  [ -n "${!v}" ] || usage
done
case "$TIMEOUT_MIN" in '' | *[!0-9]* | 0) echo "--timeout-minutes must be a whole number of 1 or more" >&2; exit 2 ;; esac

VSI_NAME="$PREFIX-worker-build"
IMAGE_NAME="$PREFIX-worker-image"
TEMPLATE="$HERE/build.yaml.tftpl"
[ -f "$TEMPLATE" ] || { echo "no build file at $TEMPLATE" >&2; exit 1; }
command -v ibmcloud >/dev/null || { echo "ibmcloud is not installed" >&2; exit 1; }
command -v python3 >/dev/null || { echo "python3 is not installed" >&2; exit 1; }

# field <python expression of j>: prints a value from the JSON on standard input.
field() { python3 -I -c 'import json,sys; j=json.load(sys.stdin); print('"$1"')'; }

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# The private CLI home. The plugin comes from the operator's home, or is installed.
OPERATOR_HOME=${IBMCLOUD_HOME:-$HOME}
export IBMCLOUD_HOME="$WORK/ibmcloud-home"
mkdir -p "$IBMCLOUD_HOME/.bluemix"
if [ -d "$OPERATOR_HOME/.bluemix/plugins" ]; then
  cp -R "$OPERATOR_HOME/.bluemix/plugins" "$IBMCLOUD_HOME/.bluemix/plugins"
else
  ibmcloud plugin install vpc-infrastructure -f -q >/dev/null
fi
export IBMCLOUD_API_KEY=${IBMCLOUD_API_KEY:-${IC_API_KEY:-}}
[ -n "$IBMCLOUD_API_KEY" ] || { echo "set IBMCLOUD_API_KEY (or IC_API_KEY) to the IBM Cloud API key" >&2; exit 2; }
ibmcloud login --no-region -q >/dev/null
ibmcloud target -r "$REGION" -g "$RG" >/dev/null
TARGET=$(ibmcloud target --output json | field "j['region']['name'] + ' ' + j['resource_group']['name']")
if [ "$TARGET" != "$REGION $RG" ]; then
  echo "the CLI is targeted at region/resource group '$TARGET', not '$REGION $RG'" >&2
  exit 1
fi

EXISTING=$(ibmcloud is images --visibility private --output JSON | field "'yes' if any(i['name']=='$IMAGE_NAME' for i in j) else 'no'")
if [ "$EXISTING" = yes ]; then
  echo "an image named $IMAGE_NAME already exists; delete it or choose another --name-prefix" >&2
  exit 1
fi

SUBNET_ZONE=$(ibmcloud is subnet "$SUBNET" --output JSON | field "j['zone']['name']")
if [ "$SUBNET_ZONE" != "$ZONE" ]; then
  echo "subnet $SUBNET is in zone $SUBNET_ZONE, not $ZONE" >&2
  exit 1
fi

STOCK=$(ibmcloud is images --visibility public --output JSON | field "next(iter(sorted((i['name'] for i in j if i['name'].startswith('ibm-ubuntu-24-04-') and '-minimal-amd64-' in i['name'] and i.get('status','available')=='available'), reverse=True)), '')")
[ -n "$STOCK" ] || { echo "no stock Ubuntu 24.04 minimal image in $REGION" >&2; exit 1; }

# The build file is a Terraform template with two variables. Escape what sed treats as special in the replacement.
ESCAPED=$(printf '%s' "$VIRTIO_URL" | sed -e 's/[\\|&]/\\&/g')
ESCAPED_CRYPTSETUP=$(printf '%s' "$CRYPTSETUP_URL" | sed -e 's/[\\|&]/\\&/g')
sed -e "s|\${virtio_win_url}|$ESCAPED|g" -e "s|\${cryptsetup_url}|$ESCAPED_CRYPTSETUP|g" "$TEMPLATE" > "$WORK/user-data.yaml"

BOOT=$(printf '{"name":"%s-boot","volume":{"name":"%s-boot","capacity":30,"profile":{"name":"general-purpose"},"user_tags":["%s"]},"delete_volume_on_instance_delete":true}' "$VSI_NAME" "$VSI_NAME" "$TAG")

echo "creating $VSI_NAME from $STOCK" >&2
CREATED=$(ibmcloud is instance-create "$VSI_NAME" "$VPC" "$ZONE" bx2-2x8 "$SUBNET" \
  --image "$STOCK" --keys "$KEY" --boot-volume "$BOOT" \
  --user-data "@$WORK/user-data.yaml" --resource-group-name "$RG" --output JSON)
VSI_ID=$(printf '%s' "$CREATED" | field "j['id']")
VSI_CRN=$(printf '%s' "$CREATED" | field "j['crn']")
ibmcloud resource tag-attach --tag-names "$TAG" --resource-id "$VSI_CRN" >/dev/null

# wait_for <what> <command printing the status> <wanted> <failed>: polls every POLL_SECONDS until the timeout.
wait_for() {
  local what=$1 cmd=$2 want=$3 bad=$4 tries=$((TIMEOUT_MIN * 60 / POLL_SECONDS)) n=0 status
  while [ "$n" -lt "$tries" ]; do
    status=$($cmd)
    [ "$status" = "$want" ] && return 0
    if [ -n "$bad" ] && [ "$status" = "$bad" ]; then
      echo "$what is $status; it will not become $want" >&2
      return 1
    fi
    n=$((n + 1))
    sleep "$POLL_SECONDS"
  done
  echo "$what did not become $want within $TIMEOUT_MIN minutes" >&2
  return 1
}

vsi_status() { ibmcloud is instance "$VSI_ID" --output JSON | field "j['status']"; }
if ! wait_for "build VSI $VSI_NAME" vsi_status stopped failed; then
  echo "the build VSI $VSI_NAME ($VSI_ID) is left in place; check it and delete it with: ibmcloud is instance-delete $VSI_ID" >&2
  exit 1
fi

VOLUME_ID=$(ibmcloud is instance "$VSI_ID" --output JSON | field "j['boot_volume_attachment']['volume']['id']")
echo "creating image $IMAGE_NAME from $VOLUME_ID" >&2
# The volume can still be busy for a moment after the VSI stops, so a refused call is tried again.
IMAGE=
for attempt in 1 2 3 4 5; do
  IMAGE=$(ibmcloud is image-create "$IMAGE_NAME" --source-volume "$VOLUME_ID" --resource-group-name "$RG" --output JSON) && break
  IMAGE=
  [ "$attempt" -lt 5 ] && sleep 15
done
if [ -z "$IMAGE" ]; then
  echo "could not create the image from volume $VOLUME_ID. The build VSI $VSI_NAME ($VSI_ID) is left in place; delete it with: ibmcloud is instance-delete $VSI_ID" >&2
  exit 1
fi
IMAGE_ID=$(printf '%s' "$IMAGE" | field "j['id']")
IMAGE_CRN=$(printf '%s' "$IMAGE" | field "j['crn']")

image_status() { ibmcloud is image "$IMAGE_ID" --output JSON | field "j['status']"; }
if ! wait_for "image $IMAGE_NAME" image_status available failed; then
  echo "the build VSI $VSI_NAME ($VSI_ID) is left in place; delete it with: ibmcloud is instance-delete $VSI_ID" >&2
  exit 1
fi
ibmcloud resource tag-attach --tag-names "$TAG" --resource-id "$IMAGE_CRN" >/dev/null

ibmcloud is instance-delete "$VSI_ID" --force >/dev/null

echo "image $IMAGE_NAME is available. Set this in the env file of v2vd:"
echo "V2V_WORKER_IMAGE=$IMAGE_NAME"
