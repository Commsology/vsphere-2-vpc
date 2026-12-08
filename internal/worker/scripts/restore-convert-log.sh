#!/bin/bash
# Prints the log virt-v2v wrote while converting a presented backup, at most the last 16 MiB.
tail -c 16777216 /scratch/v2v.log
