# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/list-devices.sh; changed: none.
lsblk -dn -b -P -o NAME,SIZE,SERIAL,VENDOR,TRAN,TYPE,PTUUID
