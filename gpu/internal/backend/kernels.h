/*
 * kernels.h is the plain C interface between the Go CUDA backend (cuda.go,
 * through cgo) and the CUDA code in kernels.cu. It holds no CUDA types, so the
 * Go side compiles against it with an ordinary C compiler.
 *
 * Every function that can fail returns 0 on success, a positive CUDA runtime
 * error code, or one of the negative DC_ERR_ codes; dc_error_string turns any
 * of them into text. All host pointers are only read or written during the
 * call and never kept.
 */
#ifndef DISTCACHE_GPU_KERNELS_H
#define DISTCACHE_GPU_KERNELS_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

/* Quantizations; the values match gpuproto.QuantF32 and gpuproto.QuantQ8. */
#define DC_QUANT_F32 0
#define DC_QUANT_Q8 1

/* DC_KMAX is the largest k one search can ask for. */
#define DC_KMAX 4096

/* Errors of our own, beside the CUDA runtime's codes. */
#define DC_ERR_K (-1)        /* k is below 1 or above DC_KMAX */
#define DC_ERR_ARG (-2)      /* a bad quantization, dimension or capacity */
#define DC_ERR_HOSTMEM (-3)  /* host malloc failed */

/* dc_mirror is one vector set's arrays in device memory. */
typedef struct dc_mirror dc_mirror;

/* dc_scratch is reusable device memory for searches and writes. */
typedef struct dc_scratch dc_scratch;

/* dc_error_string describes a return code of this interface. */
const char *dc_error_string(int code);

/* dc_device_count stores the number of CUDA devices in *n. */
int dc_device_count(int *n);

/*
 * dc_device_info describes device dev: its name (NUL-terminated, cut to
 * namelen bytes), compute capability and memory.
 */
int dc_device_info(int dev, char *name, int namelen, int *major, int *minor,
                   uint64_t *mem_total, uint64_t *mem_free);

/* dc_scratch_new creates an empty scratch area for device dev. */
int dc_scratch_new(int dev, dc_scratch **out);

/* dc_scratch_release frees a scratch area and its device memory. */
void dc_scratch_release(dc_scratch *s);

/*
 * dc_mirror_new allocates a mirror of capacity slots with every slot not
 * live. On error nothing stays allocated.
 */
int dc_mirror_new(int dev, int quant, int dim, uint64_t capacity, dc_mirror **out);

/*
 * dc_mirror_grow enlarges the mirror to capacity slots, keeping its
 * contents; the new slots are not live. On error the mirror is unchanged.
 */
int dc_mirror_grow(dc_mirror *m, uint64_t capacity);

/*
 * dc_mirror_put writes n vectors: slot slots[i] gets the vector at
 * vecs + i*vector_bytes, live flag live[i] and, for Q8, range ranges[i]
 * (ranges is ignored for F32). Every slot must be below the capacity and
 * appear at most once.
 */
int dc_mirror_put(dc_mirror *m, dc_scratch *s, const uint32_t *slots, const uint8_t *live,
                  const void *vecs, const float *ranges, int n);

/* dc_mirror_free_slots marks n slots not live; slots past the capacity are ignored. */
int dc_mirror_free_slots(dc_mirror *m, dc_scratch *s, const uint32_t *slots, int n);

/* dc_mirror_release frees the mirror's device memory and the mirror. */
void dc_mirror_release(dc_mirror *m);

/*
 * dc_search answers nq queries (stored back to back at queries, one
 * vector_bytes each, with Q8 ranges in qranges) with the k nearest live
 * slots each: nearest first, equal distances by ascending slot, and at the
 * k-th distance the lowest slots. k must be at least 1, at most DC_KMAX and
 * at most the number of live slots. Results go to out_slots and out_dists,
 * k per query, query after query.
 */
int dc_search(dc_mirror *m, dc_scratch *s, const void *queries, const float *qranges, int nq,
              int k, uint32_t *out_slots, float *out_dists);

#ifdef __cplusplus
}
#endif

#endif
