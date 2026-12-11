// Tests of the lazily allocated slice.

package lazyslice

import (
	"errors"
	"testing"
)

// TestReadFillsInOrder checks every element is set once, in order, for
// lengths around the step and the share read in chunks.
func TestReadFillsInOrder(t *testing.T) {
	for _, n := range []int{0, 1, 9, 10, 11, 79, 80, 81, 1000, 1003} {
		for _, whole := range []bool{false, true} {
			next := 0
			got, err := Read(n, 10, whole, func(part []int) error {
				for i := range part {
					part[i] = next
					next++
				}
				return nil
			})
			if err != nil || len(got) != n || cap(got) != n || next != n {
				t.Fatalf("n=%d whole=%v: len %d, filled %d, %v", n, whole, len(got), next, err)
			}
			for i, v := range got {
				if v != i {
					t.Fatalf("n=%d whole=%v: element %d is %d", n, whole, i, v)
				}
			}
		}
	}
}

// TestReadStopsEarly checks that an input that runs out before an eighth has
// arrived is never given the whole slice.
func TestReadStopsEarly(t *testing.T) {
	short := errors.New("short")
	asked := 0
	_, err := Read(1<<40, 10, false, func(part []byte) error {
		if asked += len(part); asked > 30 {
			return short
		}
		return nil
	})
	if !errors.Is(err, short) || asked != 40 {
		t.Fatal(asked, err)
	}
}
