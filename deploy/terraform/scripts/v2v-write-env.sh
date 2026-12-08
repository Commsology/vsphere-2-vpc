#!/bin/bash
# Copied from veeam-vpc-restore@14e0e58 deploy/terraform/scripts/vvr-write-env.sh; changed: v2vd names, the eight v2vd credential lines,
# each named source's login, a folder owned by root and the safe writer.
# Builds v2vd's environment file on the data volume, so it survives a replacement of the control VSI.
#   v2v-write-env <settings file> <env file on the data volume> <link> [<env file of the earlier layout>]
# The settings (from Terraform, not secret) always come from the new settings file. The credentials
# (IC_API_KEY, GOVC_USERNAME, GOVC_PASSWORD, VBR_USERNAME, VBR_PASSWORD, HYPERV_USERNAME, HYPERV_PASSWORD, OCPV_TOKEN, CLASSIC_API_KEY, and each named
# source's V2V_SRC_<NAME>_USERNAME, _PASSWORD and _TOKEN) are copied from the env file already there or, when there is
# none, from the env file of the earlier layout. The env file's folder is owned by root, group v2vd, mode 0750, so the
# v2vd user can read the file but cannot put a file or a link in its place; it is made when missing. The file is mode
# 0640, owner root, group v2vd (v2vd reads it again at a reload; every value in it is already in v2vd's own
# environment), written by v2v-safe-write, which refuses a link. <link> (/etc/v2vd.env) points at it. Nothing is printed.
# V2V_SAFE_WRITE, V2V_ENV_GROUP and V2V_ROOT_UID exist for tests.
set -euo pipefail
settings=$1 envfile=$2 link=$3 earlier=${4:-}
group=${V2V_ENV_GROUP:-v2vd}
dir=$(dirname "$envfile")
if [ ! -e "$dir" ] && [ ! -L "$dir" ]; then
  install -d -m 0750 -o "${V2V_ROOT_UID:-0}" -g "$group" "$dir"
fi
python3 "${V2V_SAFE_WRITE:-/usr/local/sbin/v2v-safe-write}" keep "$envfile" "$group" "$settings" ${earlier:+"$earlier"}
ln -sfn "$envfile" "$link"
