set -euo pipefail
# NAME, DOMAIN_XML, V2V_ARGS, KEY_ARGS and VIRTIO_WIN come from the control side. KEY_ARGS is empty or --key options that name
# files in /run/v2v-keys; it holds no key value. It is split on spaces on purpose, as V2V_ARGS is.
# V2V_ARGS is the virt-v2v-in-place options
# up to and including "-i libvirtxml"; the XML file is the last argument.
mkdir -p /scratch
chmod 666 /dev/kvm 2>/dev/null || true
rm -f /scratch/inplace.exit /scratch/inplace.log
printf '%s\n' "$DOMAIN_XML" > "/scratch/$NAME.xml"
# Trim off (P-10.3b): virt-v2v-in-place 2.4.0 has no option for it, and trimming made qemu write
# zeros over all free space (30 minutes on a 100 GB Windows disk). This wrapper starts qemu with every
# discard=unmap changed to discard=ignore. It works only with the direct backend, which passes qemu
# its drive options as plain arguments.
cat > /scratch/qemu-nodiscard <<'QEMU'
#!/bin/bash
args=(); for a in "$@"; do args+=("${a//discard=unmap/discard=ignore}"); done
exec /usr/bin/qemu-system-x86_64 "${args[@]}"
QEMU
chmod 755 /scratch/qemu-nodiscard
# The run script is a quoted heredoc: nothing in it is expanded here. NAME, V2V_ARGS and VIRTIO_WIN reach
# it as environment values. VIRTIO_WIN must be set: without it a Windows conversion installs no drivers
# and still exits 0 (P-10.3b). V2V_ARGS is split on spaces on purpose; the control side builds it from
# fixed options.
cat > /scratch/inplace-run.sh <<'RUN'
export LIBGUESTFS_BACKEND=direct LIBGUESTFS_HV=/scratch/qemu-nodiscard VIRT_V2V_TMPDIR=/scratch
# shellcheck disable=SC2086
virt-v2v-in-place $V2V_ARGS $KEY_ARGS "/scratch/$NAME.xml" > /scratch/inplace.log 2>&1
echo $? > /scratch/inplace.exit
RUN
# run detached so a dropped SSH connection does not stop a conversion that takes a long time
NAME="$NAME" V2V_ARGS="$V2V_ARGS" KEY_ARGS="$KEY_ARGS" VIRTIO_WIN="$VIRTIO_WIN" setsid nohup bash /scratch/inplace-run.sh > /dev/null 2>&1 < /dev/null &
echo started
