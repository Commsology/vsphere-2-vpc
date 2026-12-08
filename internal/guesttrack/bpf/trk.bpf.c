// SPDX-License-Identifier: GPL-2.0
// The change tracker of the in-guest agent (spec docs/specs/2026-12-04-warm-agent.md, section 4.1).
//
// Two identical tp_btf programs on block_rq_complete. A tp_btf program that fires while the same program already runs on
// this CPU (a completion in hard interrupt context nested inside one in soft interrupt context) is skipped by the kernel
// and only counted in its recursion_misses. The guard is per program, so the second program catches what the first one
// missed, and the agent reads both counters on every pass.
//
// Every request that is not a read stamps the byte of each 64 KiB block it covers with the current generation, which the
// agent keeps in the one-entry "gen" map. Plain stores, no atomics, nothing is ever cleared.
#include "vmlinux_min.h"
#include "bpf_tracing.h"

#define MAXD 8
#define PAGE 4096
#define SMALL 64
#define BLK_SHIFT 7 /* 64 KiB is 128 sectors of 512 bytes */

#define REQ_OP_MASK 0xff
#define REQ_OP_READ 0
#define REQ_OP_DRV_IN 34

/* The helper is not in the helper definitions shipped with the loader library. */
static long (*bpf_loop)(__u32 nr_loops, void *callback_fn, void *callback_ctx, __u64 flags) = (void *)181;

char LICENSE[] SEC("license") = "GPL";

struct disk {
	__u32 dev;
	__u32 used;
	__u64 base;
	__u64 nblocks;
};

struct spage {
	__u8 b[PAGE];
};

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, MAXD);
	__type(key, __u32);
	__type(value, struct disk);
} disks SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 1);
	__type(key, __u32);
	__type(value, __u32);
} gen SEC(".maps");

/* One byte per block of every tracked disk, disk after disk, in pages. The loader sets max_entries before loading. */
struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 1);
	__type(key, __u32);
	__type(value, struct spage);
} marks SEC(".maps");

/* Counters for the lab (slots 0 to 10 are written by the programs) and, in slots 14 and 15, the miss counters the agent
 * last handled, which the agent writes. */
struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 16);
	__type(key, __u32);
	__type(value, __u64);
} stats SEC(".maps");

#define RD(dst, ptr, field) bpf_probe_read_kernel(&(dst), sizeof(dst), &(ptr)->field)

static __always_inline void inc(__u32 k, __u64 v)
{
	__u64 *p = bpf_map_lookup_elem(&stats, &k);
	if (p)
		__sync_fetch_and_add(p, v);
}

static __always_inline void mark(__u64 idx, __u8 g)
{
	__u32 pg = idx / PAGE;
	struct spage *p = bpf_map_lookup_elem(&marks, &pg);
	if (p)
		p->b[idx & (PAGE - 1)] = g;
}

struct loopctx {
	__u64 start;
	__u8 g;
};

static long loop_cb(__u32 i, void *c)
{
	struct loopctx *lc = c;
	mark(lc->start + i, lc->g);
	return 0;
}

static __always_inline int handle(struct request *rq, unsigned int nr_bytes)
{
	inc(0, 1);
	if (nr_bytes == 0) {
		inc(10, 1);
		return 0;
	}
	unsigned int flags = 0;
	RD(flags, rq, cmd_flags);
	__u32 op = flags & REQ_OP_MASK;
	/* Every request that is not a read changes the disk. Write-zeroes shows as N in rwbs, so read the operation. */
	if (op == REQ_OP_READ || op == REQ_OP_DRV_IN)
		return 0;
	struct request_queue *q = 0;
	struct gendisk *gd = 0;
	RD(q, rq, q);
	if (!q)
		return 0;
	RD(gd, q, disk);
	if (!gd)
		return 0;
	int major = 0, minor = 0;
	RD(major, gd, major);
	RD(minor, gd, first_minor);
	__u32 dev = ((__u32)major << 20) | (__u32)minor;
	__u64 sector = 0;
	RD(sector, rq, __sector);
	__u64 nr = nr_bytes >> 9;
	if (nr == 0)
		nr = 1;
	struct disk *d = 0;
#pragma unroll
	for (__u32 k = 0; k < MAXD; k++) {
		__u32 kk = k;
		struct disk *x = bpf_map_lookup_elem(&disks, &kk);
		if (x && x->used && x->dev == dev) {
			d = x;
			break;
		}
	}
	if (!d)
		return 0;
	__u64 first = sector >> BLK_SHIFT;
	__u64 last = (sector + nr - 1) >> BLK_SHIFT;
	if (last >= d->nblocks) {
		inc(6, 1);
		if (first >= d->nblocks)
			return 0;
		last = d->nblocks - 1;
	}
	__u32 z = 0;
	__u32 *gp = bpf_map_lookup_elem(&gen, &z);
	if (!gp)
		return 0;
	__u8 g = (__u8)*gp;
	__u64 n = last - first + 1;
	__u64 base = d->base + first;
	inc(1, 1);
	inc(2, n);
	if (n <= SMALL) {
		for (__u32 j = 0; j < SMALL; j++) {
			if (j >= n)
				break;
			mark(base + j, g);
		}
	} else {
		inc(4, 1);
		struct loopctx lc = {.start = base, .g = g};
		bpf_loop((__u32)n, loop_cb, &lc, 0);
	}
	if ((__u8)*gp != g)
		inc(3, 1); /* the generation was raised while this request was being marked */
	return 0;
}

/* Two copies of one program. Do not merge them: the second exists so that a run the kernel skips in the first is seen. */
SEC("tp_btf/block_rq_complete")
int BPF_PROG(on_rq_a, struct request *rq, blk_status_t error, unsigned int nr_bytes)
{
	return handle(rq, nr_bytes);
}

SEC("tp_btf/block_rq_complete")
int BPF_PROG(on_rq_b, struct request *rq, blk_status_t error, unsigned int nr_bytes)
{
	return handle(rq, nr_bytes);
}
