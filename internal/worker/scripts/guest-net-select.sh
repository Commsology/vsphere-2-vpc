# Runs on the worker, on a copy of the guest's /etc at $ETC. POSIX tools only. The guest's disk is not trusted:
# a link in the copy is never followed, and a file over 1 MiB is skipped.
# Prints: a line "mac <path> <mac>" for every MAC-shaped string in a text file under $ETC (path as /etc/...);
# the line "files"; then one line, the base64 of a gzip tar of the network files that exist, with their modes.
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage/etc"
max=1048576

# ok_file succeeds for a regular file, not reached through a link, that is small and has a plain name.
ok_file() {
  p=$1
  case "$p" in "$ETC"/*) ;; *) return 1 ;; esac
  [ -f "$p" ] || return 1
  while [ "$p" != "$ETC" ] && [ "$p" != "/" ] && [ "$p" != "." ] && [ -n "$p" ]; do
    [ -L "$p" ] && return 1
    p=$(dirname "$p")
  done
  [ "$(wc -c < "$1")" -le "$max" ] || return 1
  case "${1#"$ETC"/}" in *[!A-Za-z0-9._/" "-]*) return 1 ;; esac
  return 0
}

find "$ETC" -type f | sort | while IFS= read -r f; do
  ok_file "$f" || continue
  grep -Iq . "$f" 2> /dev/null || continue
  rel=${f#"$ETC"}
  grep -oE '[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}' "$f" 2> /dev/null | sort -u | while IFS= read -r m; do
    echo "mac /etc$rel $m"
  done
done

echo files

for f in \
  "$ETC"/netplan/*.yaml \
  "$ETC"/sysconfig/network-scripts/ifcfg-* \
  "$ETC"/sysconfig/network/ifcfg-* \
  "$ETC"/NetworkManager/system-connections/*.nmconnection \
  "$ETC"/udev/rules.d/*.rules \
  "$ETC"/cloud/cloud.cfg \
  "$ETC"/cloud/cloud.cfg.d/*.cfg \
  "$ETC"/cloud/cloud-init.disabled \
  "$ETC"/default/grub; do
  ok_file "$f" || continue
  rel=${f#"$ETC"/}
  mkdir -p "$stage/etc/$(dirname "$rel")"
  cp -p "$f" "$stage/etc/$rel"
done
tar -czf - -C "$stage" etc | base64 | tr -d '\n'
echo
