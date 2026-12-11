// Package lazyslice builds a large slice from a stream whose declared length
// cannot be trusted, as when a module value is decoded from a snapshot file
// or a replication link.
package lazyslice

// proof is the share of a slice, as one over it, that must have arrived
// before the whole slice is allocated.
const proof = 8

// Read returns a slice of n elements, which fill sets in order: it is called
// with consecutive parts of the result.
//
// With whole, the caller knows the input holds all n elements, and the slice
// is allocated at once. Otherwise the first eighth is read into chunks of
// step elements, each allocated only after the one before it was filled; then
// the whole slice is allocated, the chunks are copied into it and the rest is
// read in place. So a stream that declares more than it holds costs at most
// about nine times what it really sent, and an honest one peaks at 9/8 of the
// result instead of twice.
func Read[T any](n, step int, whole bool, fill func([]T) error) ([]T, error) {
	var chunks [][]T
	got := 0
	if !whole && n > step {
		for got < n/proof {
			c := make([]T, min(step, n-got))
			if err := fill(c); err != nil {
				return nil, err
			}
			chunks = append(chunks, c)
			got += len(c)
		}
		if len(chunks) == 0 {
			// n is under proof steps: one chunk is proof enough.
			c := make([]T, step)
			if err := fill(c); err != nil {
				return nil, err
			}
			chunks, got = append(chunks, c), step
		}
	}
	all := make([]T, n)
	at := 0
	for _, c := range chunks {
		at += copy(all[at:], c)
	}
	if got < n {
		if err := fill(all[got:]); err != nil {
			return nil, err
		}
	}
	return all, nil
}
