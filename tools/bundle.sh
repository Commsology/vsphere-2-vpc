#!/usr/bin/env bash
# Writes the archive that installs v2vd on a control VSI with no internet access.
#
#   tools/bundle.sh <archive.tar.gz>
#
# It reads bin/v2vd-linux-amd64 and bin/v2v-linux-amd64 (make v2vd v2v-linux), or the files named by V2VD and V2V.
# The archive holds v2vd, v2v, install.sh, check-tagging.sh, v2vd.service, worker-image/build.sh, worker-image/build.yaml.tftpl and
# SHA256SUMS, which lists every other file. Nothing else goes in: an env file never does, and an input named *.env is
# refused, and so is a sources file: give it to the bundle's install.sh with --sources. See
# docs/guide/install-without-internet.md and docs/guide/several-sources.md.
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "usage: bundle.sh <archive.tar.gz>" >&2
  exit 2
fi
OUT=$1
ROOT=${ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}
V2VD=${V2VD:-$ROOT/bin/v2vd-linux-amd64}
V2V=${V2V:-$ROOT/bin/v2v-linux-amd64}

# The same check as the Terraform module: ELF magic and class 64-bit little-endian (bytes 0-5), machine x86-64
# (bytes 18-19). A Mac or arm64 build would be installed and then fail to start with an exec format error.
require_linux_amd64() {
  local path=$1 hex
  [ -f "$path" ] || { echo "no file at $path; run make v2vd v2v-linux" >&2; exit 1; }
  case "$path" in *.env) echo "$path is an env file; a bundle never holds one" >&2; exit 1 ;; esac
  hex=$(head -c 20 "$path" | od -An -tx1 -v | tr -d ' \n')
  if [ "${hex:0:12}" != 7f454c460201 ] || [ "${hex:36:4}" != 3e00 ]; then
    echo "$path is not a Linux x86-64 program (an ELF file for amd64); build it with make v2vd v2v-linux" >&2
    exit 1
  fi
}
require_linux_amd64 "$V2VD"
require_linux_amd64 "$V2V"

for f in deploy/install.sh deploy/check-tagging.sh deploy/v2vd.service deploy/worker-image/build.sh deploy/worker-image/build.yaml.tftpl; do
  [ -f "$ROOT/$f" ] || { echo "missing $ROOT/$f" >&2; exit 1; }
done

if command -v sha256sum >/dev/null; then SUM=sha256sum; else SUM="shasum -a 256"; fi

STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT
mkdir "$STAGE/worker-image"
install -m 0755 "$V2VD" "$STAGE/v2vd"
install -m 0755 "$V2V" "$STAGE/v2v"
install -m 0755 "$ROOT/deploy/install.sh" "$STAGE/install.sh"
install -m 0755 "$ROOT/deploy/check-tagging.sh" "$STAGE/check-tagging.sh"
install -m 0644 "$ROOT/deploy/v2vd.service" "$STAGE/v2vd.service"
install -m 0755 "$ROOT/deploy/worker-image/build.sh" "$STAGE/worker-image/build.sh"
install -m 0644 "$ROOT/deploy/worker-image/build.yaml.tftpl" "$STAGE/worker-image/build.yaml.tftpl"

FILES="v2vd v2v install.sh check-tagging.sh v2vd.service worker-image/build.sh worker-image/build.yaml.tftpl"
(cd "$STAGE" && $SUM $FILES > SHA256SUMS)

mkdir -p "$(dirname "$OUT")"
OUT_ABS=$(cd "$(dirname "$OUT")" && pwd)/$(basename "$OUT")
(cd "$STAGE" && COPYFILE_DISABLE=1 tar -czf "$OUT_ABS" $FILES SHA256SUMS)
echo "wrote $OUT"
