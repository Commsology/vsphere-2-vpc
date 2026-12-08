# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/layout.sh; changed: none.
# DEV is the device name of the presented boot disk, for example sdb.
sfdisk --json "/dev/$DEV"
