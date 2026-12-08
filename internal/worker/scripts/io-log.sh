# Copied from veeam-vpc-restore@14e0e58 internal/worker/scripts/io-log.sh; changed: none.
# What the sampler wrote during the copy, the last 4 MB at most. No file is an empty answer, not an error.
tail -c 4000000 /scratch/io.log 2>/dev/null || true
