// kernels.cu is the CUDA side of the distcache-gpu CUDA backend: device
// memory for mirrors, the write and free kernels, and the exact top-k search.
// The Go side (cuda.go) calls it through the plain C interface in kernels.h.
//
// Search works in two kernels per group of queries:
//
//  1. A tiled distance kernel computes, for every (query, slot) pair, the
//     distance with exactly the float32 operations of gpuproto.DistQ8 or
//     gpuproto.DistF32 (each step an explicitly rounded __f*_rn intrinsic, so
//     no FMA contraction is possible even without -fmad=false) and stores it
//     as an order-preserving 32-bit key; slots not live get 0xFFFFFFFF.
//  2. A selection kernel, one block per query, finds the k-th smallest key by
//     a four-pass 8-bit radix select, collects every key below it plus the
//     lowest slots equal to it (in slot order, which gives the CPU backend's
//     cut at a tie), and bitonic-sorts those k (key, slot) pairs.
//
// Build with: nvcc -arch=sm_52 -gencode arch=compute_52,code=compute_52
// -fmad=false -O3 (see gpu/Makefile).

#include <cuda_runtime.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#include "kernels.h"

// Distance kernel tile: TS slots by TQ queries per block of 16 x 16
// threads, walking the dimension DC components at a time. DC is a multiple
// of 8 so the F32 blocks of 8 never straddle two chunks.
#define TS 64
#define TQ 16
#define DC 32

// SEL_THREADS is the selection kernel's block size.
#define SEL_THREADS 512

// KEYS_BUDGET bounds the key buffer: queries are processed in groups whose
// rows of keys fit in it (at least one query per group).
#define KEYS_BUDGET ((size_t)64 << 20)

// NOT_LIVE is the key of a slot that is not live; it sorts after every real
// distance (it is the key of one NaN pattern only).
#define NOT_LIVE 0xFFFFFFFFu

// dc_mirror is one vector set's arrays on device dev.
struct dc_mirror {
    int dev;
    int quant;
    int dim;
    uint64_t cap;
    void *vecs;      // cap * vector bytes, row-major
    float *ranges;   // cap ranges, Q8 only
    uint8_t *live;   // cap flags
};

// Scratch buffer indexes.
enum {
    S_QUERIES,
    S_QRANGES,
    S_KEYS,
    S_OUT_SLOTS,
    S_OUT_DISTS,
    S_PUT_VECS,
    S_PUT_SLOTS,
    S_PUT_LIVE,
    S_PUT_RANGES,
    S_COUNT
};

// dc_scratch is a set of device buffers that only grow.
struct dc_scratch {
    int dev;
    void *buf[S_COUNT];
    size_t size[S_COUNT];
};

// vec_bytes is the stored size of one vector.
static size_t vec_bytes(int quant, int dim) {
    return quant == DC_QUANT_Q8 ? (size_t)dim : 4 * (size_t)dim;
}

// ensure makes scratch buffer i at least need bytes.
static cudaError_t ensure(dc_scratch *s, int i, size_t need) {
    if (s->size[i] >= need) {
        return cudaSuccess;
    }
    if (s->buf[i] != NULL) {
        cudaFree(s->buf[i]);
        s->buf[i] = NULL;
        s->size[i] = 0;
    }
    size_t want = need + need / 4;
    void *p = NULL;
    cudaError_t err = cudaMalloc(&p, want);
    if (err != cudaSuccess) {
        cudaGetLastError();
        err = cudaMalloc(&p, need);
        if (err != cudaSuccess) {
            cudaGetLastError();
            return err;
        }
        want = need;
    }
    s->buf[i] = p;
    s->size[i] = want;
    return cudaSuccess;
}

// order_key maps a distance to a uint32 that sorts as the float does. -0 is
// folded into +0 first, since the CPU compares them as equal.
__device__ __forceinline__ uint32_t order_key(float d) {
    uint32_t u = __float_as_uint(d);
    if (u == 0x80000000u) {
        u = 0;
    }
    return (u & 0x80000000u) ? ~u : (u | 0x80000000u);
}

// key_dist turns an order_key back into the distance.
__device__ __forceinline__ float key_dist(uint32_t k) {
    return __uint_as_float((k & 0x80000000u) ? (k & 0x7FFFFFFFu) : ~k);
}

// q8_dist is gpuproto.DistQ8 given the integer dot product, with the same
// float32 operations in the same order.
__device__ __forceinline__ float q8_dist(int dot, float rx, float ry) {
    if (rx == 0.0f || ry == 0.0f) {
        return 1.0f;
    }
    float scale = __fmul_rn(__fdiv_rn(rx, 127.0f), __fdiv_rn(ry, 127.0f));
    float d = __fsub_rn(1.0f, __fmul_rn(__int2float_rn(dot), scale));
    if (d < 0.0f) {
        return 0.0f;
    }
    if (d > 2.0f) {
        return 2.0f;
    }
    return d;
}

// dist_q8_kernel writes the keys of queries q[0..nq) against slots
// [0, cap): keys[qi*cap + s]. Grid: x over slot tiles, y over query tiles;
// block 16 x 16. Dot products accumulate as wrapping 32-bit integers, which
// is what Go's int32 arithmetic does, so any dimension gives the same value.
__global__ void dist_q8_kernel(const int8_t *__restrict__ vecs, const float *__restrict__ ranges,
                               const uint8_t *__restrict__ live, int dim, uint32_t cap,
                               const int8_t *__restrict__ q, const float *__restrict__ qr, int nq,
                               uint32_t *__restrict__ keys) {
    // Rows padded to 36 bytes (9 words) so the 16 slot rows a half-warp reads
    // fall in different banks.
    __shared__ int8_t ss[TS][DC + 4];
    __shared__ int8_t sq[TQ][DC + 4];
    const int tx = threadIdx.x, ty = threadIdx.y, tid = ty * 16 + tx;
    const uint32_t s0 = blockIdx.x * TS;
    const int q0 = blockIdx.y * TQ;
    uint32_t acc[4] = {0, 0, 0, 0};
    for (int c0 = 0; c0 < dim; c0 += DC) {
        const int len = min(DC, dim - c0);
        for (int i = tid; i < TS * DC; i += 256) {
            const int r = i / DC, c = i % DC;
            const uint32_t s = s0 + r;
            int8_t v = 0;
            if (s < cap && c < len) {
                v = vecs[(size_t)s * dim + c0 + c];
            }
            ss[r][c] = v;
        }
        for (int i = tid; i < TQ * DC; i += 256) {
            const int r = i / DC, c = i % DC;
            const int qi = q0 + r;
            int8_t v = 0;
            if (qi < nq && c < len) {
                v = q[(size_t)qi * dim + c0 + c];
            }
            sq[r][c] = v;
        }
        __syncthreads();
        for (int c = 0; c < len; c++) {
            const int qv = sq[ty][c];
#pragma unroll
            for (int r = 0; r < 4; r++) {
                acc[r] += (uint32_t)(qv * (int)ss[tx + 16 * r][c]);
            }
        }
        __syncthreads();
    }
    const int qi = q0 + ty;
    if (qi >= nq) {
        return;
    }
    const float rq = qr[qi];
#pragma unroll
    for (int r = 0; r < 4; r++) {
        const uint32_t s = s0 + tx + 16 * r;
        if (s >= cap) {
            continue;
        }
        uint32_t key = NOT_LIVE;
        if (live[s]) {
            key = order_key(q8_dist((int)acc[r], rq, ranges[s]));
        }
        keys[(size_t)qi * cap + s] = key;
    }
}

// dist_f32_kernel is dist_q8_kernel for F32: one accumulation chain per
// (query, slot) pair in gpuproto.DistF32's order, two accumulators over
// blocks of 8 components and the tail added to the first, each product and
// sum rounded on its own.
__global__ void dist_f32_kernel(const float *__restrict__ vecs, const uint8_t *__restrict__ live,
                                int dim, uint32_t cap, const float *__restrict__ q, int nq,
                                uint32_t *__restrict__ keys) {
    // Rows padded to 33 words so the 16 slot rows a half-warp reads fall in
    // different banks.
    __shared__ float ss[TS][DC + 1];
    __shared__ float sq[TQ][DC + 1];
    const int tx = threadIdx.x, ty = threadIdx.y, tid = ty * 16 + tx;
    const uint32_t s0 = blockIdx.x * TS;
    const int q0 = blockIdx.y * TQ;
    float d0[4] = {0.0f, 0.0f, 0.0f, 0.0f};
    float d1[4] = {0.0f, 0.0f, 0.0f, 0.0f};
    for (int c0 = 0; c0 < dim; c0 += DC) {
        const int len = min(DC, dim - c0);
        for (int i = tid; i < TS * DC; i += 256) {
            const int r = i / DC, c = i % DC;
            const uint32_t s = s0 + r;
            float v = 0.0f;
            if (s < cap && c < len) {
                v = vecs[(size_t)s * dim + c0 + c];
            }
            ss[r][c] = v;
        }
        for (int i = tid; i < TQ * DC; i += 256) {
            const int r = i / DC, c = i % DC;
            const int qi = q0 + r;
            float v = 0.0f;
            if (qi < nq && c < len) {
                v = q[(size_t)qi * dim + c0 + c];
            }
            sq[r][c] = v;
        }
        __syncthreads();
        // Full blocks of 8: only the last chunk can be shorter than DC, and
        // its blocks still start at multiples of 8 of the whole vector.
        const int full = len & ~7;
        for (int c = 0; c < full; c += 8) {
            const float x0 = sq[ty][c], x1 = sq[ty][c + 1], x2 = sq[ty][c + 2], x3 = sq[ty][c + 3];
            const float x4 = sq[ty][c + 4], x5 = sq[ty][c + 5], x6 = sq[ty][c + 6], x7 = sq[ty][c + 7];
#pragma unroll
            for (int r = 0; r < 4; r++) {
                const float *y = ss[tx + 16 * r] + c;
                float t0 = __fadd_rn(__fadd_rn(__fadd_rn(__fmul_rn(x0, y[0]), __fmul_rn(x1, y[1])),
                                               __fmul_rn(x2, y[2])),
                                     __fmul_rn(x3, y[3]));
                float t1 = __fadd_rn(__fadd_rn(__fadd_rn(__fmul_rn(x4, y[4]), __fmul_rn(x5, y[5])),
                                               __fmul_rn(x6, y[6])),
                                     __fmul_rn(x7, y[7]));
                d0[r] = __fadd_rn(d0[r], t0);
                d1[r] = __fadd_rn(d1[r], t1);
            }
        }
        // The tail (fewer than 8 components, last chunk only) goes into d0
        // one product at a time.
        for (int c = full; c < len; c++) {
            const float x = sq[ty][c];
#pragma unroll
            for (int r = 0; r < 4; r++) {
                d0[r] = __fadd_rn(d0[r], __fmul_rn(x, ss[tx + 16 * r][c]));
            }
        }
        __syncthreads();
    }
    const int qi = q0 + ty;
    if (qi >= nq) {
        return;
    }
#pragma unroll
    for (int r = 0; r < 4; r++) {
        const uint32_t s = s0 + tx + 16 * r;
        if (s >= cap) {
            continue;
        }
        uint32_t key = NOT_LIVE;
        if (live[s]) {
            key = order_key(__fsub_rn(1.0f, __fadd_rn(d0[r], d1[r])));
        }
        keys[(size_t)qi * cap + s] = key;
    }
}

// select_kernel picks, for query blockIdx.x, the k smallest (key, slot)
// pairs of its row of n keys and writes them sorted: nearest first, ties by
// slot. pow2 is the smallest power of two at least k; the dynamic shared
// memory holds pow2 64-bit candidates.
__global__ void select_kernel(const uint32_t *__restrict__ keys, uint32_t n, int k, int pow2,
                              uint32_t *__restrict__ out_slots, float *__restrict__ out_dists) {
    extern __shared__ unsigned long long cand[];
    __shared__ uint32_t hist[256];
    __shared__ uint32_t s_prefix, s_mask;
    __shared__ int s_rem, s_less, s_eq_base;
    __shared__ int warp_sums[SEL_THREADS / 32];

    const uint32_t *row = keys + (size_t)blockIdx.x * n;
    const int tid = threadIdx.x;

    // Radix select: after four 8-bit passes from the top, s_prefix is the
    // k-th smallest key and s_rem how many keys equal to it are taken.
    if (tid == 0) {
        s_prefix = 0;
        s_mask = 0;
        s_rem = k;
    }
    for (int shift = 24; shift >= 0; shift -= 8) {
        for (int i = tid; i < 256; i += blockDim.x) {
            hist[i] = 0;
        }
        __syncthreads();
        const uint32_t prefix = s_prefix, mask = s_mask;
        for (uint32_t i = tid; i < n; i += blockDim.x) {
            const uint32_t key = row[i];
            if ((key & mask) == prefix) {
                atomicAdd(&hist[(key >> shift) & 255u], 1u);
            }
        }
        __syncthreads();
        if (tid == 0) {
            const uint32_t rem = (uint32_t)s_rem;
            uint32_t cum = 0;
            int d = 0;
            for (; d < 255; d++) {
                if (cum + hist[d] >= rem) {
                    break;
                }
                cum += hist[d];
            }
            s_rem = (int)(rem - cum);
            s_prefix = prefix | ((uint32_t)d << shift);
            s_mask = mask | (255u << shift);
        }
        __syncthreads();
    }
    const uint32_t kth = s_prefix;
    const int take = s_rem;
    const int less = k - take;

    // Collect: keys below kth in any order into cand[0, less); keys equal to
    // kth in slot order into cand[less, k) until take of them are in.
    if (tid == 0) {
        s_less = 0;
        s_eq_base = 0;
    }
    __syncthreads();
    const int lane = tid & 31, warp = tid >> 5;
    for (uint32_t base = 0; base < n; base += blockDim.x) {
        const uint32_t i = base + tid;
        const uint32_t key = i < n ? row[i] : NOT_LIVE;
        const bool is_less = i < n && key < kth;
        const bool is_eq = i < n && key == kth;
        if (is_less) {
            const int p = atomicAdd(&s_less, 1);
            cand[p] = ((unsigned long long)key << 32) | i;
        }
        const unsigned ballot = __ballot_sync(0xFFFFFFFFu, is_eq);
        if (lane == 0) {
            warp_sums[warp] = __popc(ballot);
        }
        __syncthreads();
        int before = 0, total = 0;
        for (int w = 0; w < (int)(blockDim.x >> 5); w++) {
            if (w < warp) {
                before += warp_sums[w];
            }
            total += warp_sums[w];
        }
        const int rank = s_eq_base + before + __popc(ballot & ((1u << lane) - 1u));
        if (is_eq && rank < take) {
            cand[less + rank] = ((unsigned long long)key << 32) | i;
        }
        __syncthreads();
        if (tid == 0) {
            s_eq_base += total;
        }
        __syncthreads();
    }
    for (int i = k + tid; i < pow2; i += blockDim.x) {
        cand[i] = ~0ull;
    }

    // Bitonic sort of cand[0, pow2) ascending.
    for (int size = 2; size <= pow2; size <<= 1) {
        for (int stride = size >> 1; stride > 0; stride >>= 1) {
            __syncthreads();
            for (int t = tid; t < pow2 / 2; t += blockDim.x) {
                const int lo = 2 * t - (t & (stride - 1));
                const int hi = lo + stride;
                const bool up = (lo & size) == 0;
                const unsigned long long a = cand[lo], b = cand[hi];
                if ((a > b) == up) {
                    cand[lo] = b;
                    cand[hi] = a;
                }
            }
        }
    }
    __syncthreads();
    for (int i = tid; i < k; i += blockDim.x) {
        const unsigned long long c = cand[i];
        out_slots[(size_t)blockIdx.x * k + i] = (uint32_t)c;
        out_dists[(size_t)blockIdx.x * k + i] = key_dist((uint32_t)(c >> 32));
    }
}

// put_kernel copies staged vector i (block i) into its slot and sets the
// slot's live flag and range.
__global__ void put_kernel(uint8_t *__restrict__ vecs, float *__restrict__ ranges,
                           uint8_t *__restrict__ live, size_t vb, const uint8_t *__restrict__ st_vecs,
                           const uint32_t *__restrict__ st_slots, const uint8_t *__restrict__ st_live,
                           const float *__restrict__ st_ranges) {
    const size_t i = blockIdx.x;
    const size_t s = st_slots[i];
    for (size_t j = threadIdx.x; j < vb; j += blockDim.x) {
        vecs[s * vb + j] = st_vecs[i * vb + j];
    }
    if (threadIdx.x == 0) {
        live[s] = st_live[i];
        if (ranges != NULL) {
            ranges[s] = st_ranges[i];
        }
    }
}

// free_kernel clears the live flag of every listed slot below cap.
__global__ void free_kernel(uint8_t *__restrict__ live, uint64_t cap,
                            const uint32_t *__restrict__ slots, int n) {
    const int i = blockIdx.x * blockDim.x + threadIdx.x;
    if (i < n && slots[i] < cap) {
        live[slots[i]] = 0;
    }
}

extern "C" {

// dc_error_string implements kernels.h.
const char *dc_error_string(int code) {
    switch (code) {
    case DC_ERR_K:
        return "k out of range";
    case DC_ERR_ARG:
        return "bad quantization, dimension or capacity";
    case DC_ERR_HOSTMEM:
        return "out of host memory";
    }
    return cudaGetErrorString((cudaError_t)code);
}

// dc_device_count implements kernels.h.
int dc_device_count(int *n) {
    *n = 0;
    cudaError_t err = cudaGetDeviceCount(n);
    if (err != cudaSuccess) {
        cudaGetLastError();
        *n = 0;
    }
    return (int)err;
}

// dc_device_info implements kernels.h.
int dc_device_info(int dev, char *name, int namelen, int *major, int *minor,
                   uint64_t *mem_total, uint64_t *mem_free) {
    cudaDeviceProp p;
    cudaError_t err = cudaGetDeviceProperties(&p, dev);
    if (err != cudaSuccess) {
        cudaGetLastError();
        return (int)err;
    }
    if (namelen > 0) {
        strncpy(name, p.name, (size_t)namelen - 1);
        name[namelen - 1] = 0;
    }
    *major = p.major;
    *minor = p.minor;
    if ((err = cudaSetDevice(dev)) != cudaSuccess) {
        cudaGetLastError();
        return (int)err;
    }
    size_t fr = 0, tot = 0;
    if ((err = cudaMemGetInfo(&fr, &tot)) != cudaSuccess) {
        cudaGetLastError();
        return (int)err;
    }
    *mem_total = tot;
    *mem_free = fr;
    return 0;
}

// dc_scratch_new implements kernels.h.
int dc_scratch_new(int dev, dc_scratch **out) {
    dc_scratch *s = (dc_scratch *)calloc(1, sizeof(dc_scratch));
    if (s == NULL) {
        return DC_ERR_HOSTMEM;
    }
    s->dev = dev;
    *out = s;
    return 0;
}

// dc_scratch_release implements kernels.h.
void dc_scratch_release(dc_scratch *s) {
    if (s == NULL) {
        return;
    }
    cudaSetDevice(s->dev);
    for (int i = 0; i < S_COUNT; i++) {
        if (s->buf[i] != NULL) {
            cudaFree(s->buf[i]);
        }
    }
    free(s);
}

// alloc_arrays allocates the arrays for capacity slots into *vecs, *ranges
// and *live, with every flag 0. On error it frees what it allocated.
static cudaError_t alloc_arrays(int quant, int dim, uint64_t capacity, void **vecs,
                                float **ranges, uint8_t **live) {
    *vecs = NULL;
    *ranges = NULL;
    *live = NULL;
    if (capacity == 0) {
        return cudaSuccess;
    }
    cudaError_t err = cudaMalloc(vecs, capacity * vec_bytes(quant, dim));
    if (err == cudaSuccess && quant == DC_QUANT_Q8) {
        err = cudaMalloc((void **)ranges, capacity * sizeof(float));
    }
    if (err == cudaSuccess) {
        err = cudaMalloc((void **)live, capacity);
    }
    if (err == cudaSuccess) {
        err = cudaMemset(*live, 0, capacity);
    }
    if (err != cudaSuccess) {
        cudaGetLastError();
        cudaFree(*vecs);
        cudaFree(*ranges);
        cudaFree(*live);
        *vecs = NULL;
        *ranges = NULL;
        *live = NULL;
    }
    return err;
}

// capacity_ok reports whether a capacity can be indexed by the kernels
// (32-bit slots) and its byte size does not overflow.
static int capacity_ok(int dim, uint64_t capacity) {
    if (capacity > ((uint64_t)1 << 31)) {
        return 0;
    }
    return capacity == 0 || (uint64_t)dim * 4 <= UINT64_MAX / capacity;
}

// dc_mirror_new implements kernels.h.
int dc_mirror_new(int dev, int quant, int dim, uint64_t capacity, dc_mirror **out) {
    if ((quant != DC_QUANT_Q8 && quant != DC_QUANT_F32) || dim <= 0 || !capacity_ok(dim, capacity)) {
        return DC_ERR_ARG;
    }
    cudaError_t err = cudaSetDevice(dev);
    if (err != cudaSuccess) {
        cudaGetLastError();
        return (int)err;
    }
    dc_mirror *m = (dc_mirror *)calloc(1, sizeof(dc_mirror));
    if (m == NULL) {
        return DC_ERR_HOSTMEM;
    }
    m->dev = dev;
    m->quant = quant;
    m->dim = dim;
    if ((err = alloc_arrays(quant, dim, capacity, &m->vecs, &m->ranges, &m->live)) != cudaSuccess) {
        free(m);
        return (int)err;
    }
    m->cap = capacity;
    *out = m;
    return 0;
}

// dc_mirror_grow implements kernels.h.
int dc_mirror_grow(dc_mirror *m, uint64_t capacity) {
    if (capacity <= m->cap) {
        return 0;
    }
    if (!capacity_ok(m->dim, capacity)) {
        return DC_ERR_ARG;
    }
    cudaError_t err = cudaSetDevice(m->dev);
    if (err != cudaSuccess) {
        cudaGetLastError();
        return (int)err;
    }
    void *vecs;
    float *ranges;
    uint8_t *live;
    if ((err = alloc_arrays(m->quant, m->dim, capacity, &vecs, &ranges, &live)) != cudaSuccess) {
        return (int)err;
    }
    if (m->cap > 0) {
        err = cudaMemcpy(vecs, m->vecs, m->cap * vec_bytes(m->quant, m->dim), cudaMemcpyDeviceToDevice);
        if (err == cudaSuccess && ranges != NULL) {
            err = cudaMemcpy(ranges, m->ranges, m->cap * sizeof(float), cudaMemcpyDeviceToDevice);
        }
        if (err == cudaSuccess) {
            err = cudaMemcpy(live, m->live, m->cap, cudaMemcpyDeviceToDevice);
        }
        if (err != cudaSuccess) {
            cudaGetLastError();
            cudaFree(vecs);
            cudaFree(ranges);
            cudaFree(live);
            return (int)err;
        }
    }
    cudaFree(m->vecs);
    cudaFree(m->ranges);
    cudaFree(m->live);
    m->vecs = vecs;
    m->ranges = ranges;
    m->live = live;
    m->cap = capacity;
    return 0;
}

// dc_mirror_put implements kernels.h.
int dc_mirror_put(dc_mirror *m, dc_scratch *s, const uint32_t *slots, const uint8_t *live,
                  const void *vecs, const float *ranges, int n) {
    if (n <= 0) {
        return 0;
    }
    const size_t vb = vec_bytes(m->quant, m->dim);
    const int q8 = m->quant == DC_QUANT_Q8;
    cudaError_t err = cudaSetDevice(m->dev);
    if (err == cudaSuccess) err = ensure(s, S_PUT_VECS, (size_t)n * vb);
    if (err == cudaSuccess) err = ensure(s, S_PUT_SLOTS, (size_t)n * 4);
    if (err == cudaSuccess) err = ensure(s, S_PUT_LIVE, (size_t)n);
    if (err == cudaSuccess && q8) err = ensure(s, S_PUT_RANGES, (size_t)n * 4);
    if (err == cudaSuccess)
        err = cudaMemcpy(s->buf[S_PUT_VECS], vecs, (size_t)n * vb, cudaMemcpyHostToDevice);
    if (err == cudaSuccess)
        err = cudaMemcpy(s->buf[S_PUT_SLOTS], slots, (size_t)n * 4, cudaMemcpyHostToDevice);
    if (err == cudaSuccess)
        err = cudaMemcpy(s->buf[S_PUT_LIVE], live, (size_t)n, cudaMemcpyHostToDevice);
    if (err == cudaSuccess && q8)
        err = cudaMemcpy(s->buf[S_PUT_RANGES], ranges, (size_t)n * 4, cudaMemcpyHostToDevice);
    if (err == cudaSuccess) {
        put_kernel<<<n, 128>>>((uint8_t *)m->vecs, q8 ? m->ranges : NULL, m->live, vb,
                               (const uint8_t *)s->buf[S_PUT_VECS], (const uint32_t *)s->buf[S_PUT_SLOTS],
                               (const uint8_t *)s->buf[S_PUT_LIVE],
                               q8 ? (const float *)s->buf[S_PUT_RANGES] : NULL);
        err = cudaGetLastError();
    }
    if (err == cudaSuccess) {
        err = cudaDeviceSynchronize();
    }
    if (err != cudaSuccess) {
        cudaGetLastError();
    }
    return (int)err;
}

// dc_mirror_free_slots implements kernels.h.
int dc_mirror_free_slots(dc_mirror *m, dc_scratch *s, const uint32_t *slots, int n) {
    if (n <= 0 || m->cap == 0) {
        return 0;
    }
    cudaError_t err = cudaSetDevice(m->dev);
    if (err == cudaSuccess) err = ensure(s, S_PUT_SLOTS, (size_t)n * 4);
    if (err == cudaSuccess)
        err = cudaMemcpy(s->buf[S_PUT_SLOTS], slots, (size_t)n * 4, cudaMemcpyHostToDevice);
    if (err == cudaSuccess) {
        free_kernel<<<(n + 255) / 256, 256>>>(m->live, m->cap, (const uint32_t *)s->buf[S_PUT_SLOTS], n);
        err = cudaGetLastError();
    }
    if (err == cudaSuccess) {
        err = cudaDeviceSynchronize();
    }
    if (err != cudaSuccess) {
        cudaGetLastError();
    }
    return (int)err;
}

// dc_mirror_release implements kernels.h.
void dc_mirror_release(dc_mirror *m) {
    if (m == NULL) {
        return;
    }
    cudaSetDevice(m->dev);
    cudaFree(m->vecs);
    cudaFree(m->ranges);
    cudaFree(m->live);
    free(m);
}

// dc_search implements kernels.h.
int dc_search(dc_mirror *m, dc_scratch *s, const void *queries, const float *qranges, int nq,
              int k, uint32_t *out_slots, float *out_dists) {
    if (k < 1 || k > DC_KMAX || (uint64_t)k > m->cap) {
        return DC_ERR_K;
    }
    if (nq <= 0) {
        return 0;
    }
    const size_t vb = vec_bytes(m->quant, m->dim);
    const int q8 = m->quant == DC_QUANT_Q8;
    const uint32_t cap = (uint32_t)m->cap;
    size_t group = KEYS_BUDGET / ((size_t)cap * 4);
    if (group < 1) group = 1;
    if (group > (size_t)nq) group = (size_t)nq;
    int pow2 = 1;
    while (pow2 < k) pow2 <<= 1;

    cudaError_t err = cudaSetDevice(m->dev);
    if (err == cudaSuccess) err = ensure(s, S_QUERIES, (size_t)nq * vb);
    if (err == cudaSuccess && q8) err = ensure(s, S_QRANGES, (size_t)nq * 4);
    if (err == cudaSuccess) err = ensure(s, S_KEYS, group * cap * 4);
    if (err == cudaSuccess) err = ensure(s, S_OUT_SLOTS, (size_t)nq * k * 4);
    if (err == cudaSuccess) err = ensure(s, S_OUT_DISTS, (size_t)nq * k * 4);
    if (err == cudaSuccess)
        err = cudaMemcpy(s->buf[S_QUERIES], queries, (size_t)nq * vb, cudaMemcpyHostToDevice);
    if (err == cudaSuccess && q8)
        err = cudaMemcpy(s->buf[S_QRANGES], qranges, (size_t)nq * 4, cudaMemcpyHostToDevice);

    uint32_t *keys = (uint32_t *)s->buf[S_KEYS];
    uint32_t *oslots = (uint32_t *)s->buf[S_OUT_SLOTS];
    float *odists = (float *)s->buf[S_OUT_DISTS];
    for (size_t g0 = 0; err == cudaSuccess && g0 < (size_t)nq; g0 += group) {
        const int gn = (int)((size_t)nq - g0 < group ? (size_t)nq - g0 : group);
        dim3 block(16, 16);
        dim3 grid((cap + TS - 1) / TS, (gn + TQ - 1) / TQ);
        if (q8) {
            dist_q8_kernel<<<grid, block>>>((const int8_t *)m->vecs, m->ranges, m->live, m->dim, cap,
                                            (const int8_t *)s->buf[S_QUERIES] + g0 * vb,
                                            (const float *)s->buf[S_QRANGES] + g0, gn, keys);
        } else {
            dist_f32_kernel<<<grid, block>>>((const float *)m->vecs, m->live, m->dim, cap,
                                             (const float *)s->buf[S_QUERIES] + g0 * m->dim, gn, keys);
        }
        err = cudaGetLastError();
        if (err == cudaSuccess) {
            select_kernel<<<gn, SEL_THREADS, (size_t)pow2 * sizeof(unsigned long long)>>>(
                keys, cap, k, pow2, oslots + g0 * k, odists + g0 * k);
            err = cudaGetLastError();
        }
    }
    if (err == cudaSuccess)
        err = cudaMemcpy(out_slots, oslots, (size_t)nq * k * 4, cudaMemcpyDeviceToHost);
    if (err == cudaSuccess)
        err = cudaMemcpy(out_dists, odists, (size_t)nq * k * 4, cudaMemcpyDeviceToHost);
    if (err != cudaSuccess) {
        cudaGetLastError();
    }
    return (int)err;
}

}  // extern "C"
