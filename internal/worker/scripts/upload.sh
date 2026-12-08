set -euo pipefail
# DEST and MODE come from the control side; the file arrives on stdin.
umask 077
mkdir -p "$(dirname "$DEST")"
cat > "$DEST.upload"
chmod "$MODE" "$DEST.upload"
mv -f "$DEST.upload" "$DEST"
