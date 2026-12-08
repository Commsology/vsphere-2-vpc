# Runs once in the worker's user data, before any volume is attached (issue 83). A copied guest disk can carry the
# same file system labels and UUIDs as the worker's own disk (an Ubuntu guest on an Ubuntu worker). When the copy
# is written, /dev/disk/by-label/BOOT moves to it and systemd unmounts the worker's /boot; supermin then finds no
# kernel and the conversion fails. This rewrites each LABEL=, UUID= or PARTUUID= line of a mounted file system to
# the boot volume's PCI path, which no other disk can take, and reloads systemd. Lines for file systems that are
# not mounted are left as they are. FSTAB and BYPATH are for tests.
set -eu
fstab=${FSTAB:-/etc/fstab}
bypath=${BYPATH:-/dev/disk/by-path}
out=$(mktemp)
trap 'rm -f "$out"' EXIT
while IFS= read -r line || [ -n "$line" ]; do
	case $line in
	LABEL=* | UUID=* | PARTUUID=*)
		set -f
		# shellcheck disable=SC2086
		set -- $line
		set +f
		src=$(findmnt -n -o SOURCE --mountpoint "$2" 2>/dev/null || true)
		if [ -z "$src" ]; then
			printf '%s\n' "$line" >>"$out"
			continue
		fi
		dev=$(readlink -f "$src")
		link=""
		for l in "$bypath"/*; do
			if [ "$(readlink -f "$l")" = "$dev" ]; then
				link=$l
				break
			fi
		done
		if [ -z "$link" ]; then
			echo "pin-mounts: no stable path in $bypath for $2 (mounted from $src)" >&2
			exit 1
		fi
		printf '%s%s\n' "$link" "${line#"$1"}" >>"$out"
		;;
	*) printf '%s\n' "$line" >>"$out" ;;
	esac
done <"$fstab"
cat "$out" >"$fstab"
if command -v systemctl >/dev/null 2>&1; then
	systemctl daemon-reload
fi
echo "pin-mounts: done"
