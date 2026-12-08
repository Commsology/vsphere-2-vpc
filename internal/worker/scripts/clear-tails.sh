set -uo pipefail
# DISKS is "<device>:<written bytes> ..." from the control side; clear-tail.sh is in front of this script. It clears what lies
# after the written bytes of each device and prints "cleared <device> <bytes>" for each, so the control side can say so in the
# move's notes (#581). A device that cannot be cleared stops it with a message and a failure.
for pair in $DISKS; do
  dev=${pair%%:*}
  written=${pair#*:}
  cleared=$(clear_tail "$dev" "$written") || { echo "could not clear what lies after the disk on $dev"; exit 1; }
  echo "cleared $dev ${cleared#cleared }"
done
