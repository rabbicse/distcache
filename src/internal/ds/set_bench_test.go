package ds

import (
	"strconv"
	"testing"
)

// BenchmarkSetOps covers the operations of a set that is never popped, on
// sets of n: Has, Add of a member already there, and Add of a new member
// followed by its Rem.
func BenchmarkSetOps(b *testing.B) {
	const spread = 1024
	for _, n := range []int{100, 100_000} {
		s := NewSet()
		for i := range n {
			s.Add("element:" + strconv.Itoa(i))
		}
		var present, absent [spread]string
		for i := range spread {
			present[i] = "element:" + strconv.Itoa(i*97%n)
			absent[i] = "element:" + strconv.Itoa(n+i)
		}
		b.Run("Has/"+strconv.Itoa(n), func(b *testing.B) {
			for i := 0; b.Loop(); i++ {
				s.Has(present[i%spread])
			}
		})
		b.Run("AddExisting/"+strconv.Itoa(n), func(b *testing.B) {
			for i := 0; b.Loop(); i++ {
				s.Add(present[i%spread])
			}
		})
		b.Run("Add+Rem/"+strconv.Itoa(n), func(b *testing.B) {
			for i := 0; b.Loop(); i++ {
				s.Add(absent[i%spread])
				s.Rem(absent[i%spread])
			}
		})
	}
}
