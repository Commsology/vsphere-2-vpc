/* Only the kernel structures the tracker reads, as CO-RE records: the loader rewrites each field offset for the running
 * kernel from its BTF, so these definitions do not have to match any one kernel. Field names are those of Linux 5.14
 * to 6.x. Standing in for a generated vmlinux.h so that no bpftool is needed at build time. */
#pragma once

#include "common.h"

#pragma clang attribute push(__attribute__((preserve_access_index)), apply_to = record)

typedef __u8 blk_status_t;

struct gendisk {
	int major;
	int first_minor;
};

struct request_queue {
	struct gendisk *disk;
};

struct request {
	struct request_queue *q;
	unsigned int cmd_flags;
	__u64 __sector;
};

#pragma clang attribute pop
