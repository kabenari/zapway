package credpool

import (
	"context"
	"fmt"
	"testing"
)

// BenchmarkPick is informational: Pick must stay O(n) and allocation-free.
func BenchmarkPick(b *testing.B) {
	for _, n := range []int{1, 4, 16} {
		w := make([]int, n)
		for i := range w {
			w[i] = i + 1
		}
		ctx := context.Background()
		b.Run(fmt.Sprintf("n=%d/serial", n), func(b *testing.B) {
			p := New(creds(w...), Options{})
			b.ReportAllocs()
			for b.Loop() {
				_, _ = p.Pick(ctx)
			}
		})
		b.Run(fmt.Sprintf("n=%d/parallel", n), func(b *testing.B) {
			p := New(creds(w...), Options{})
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					_, _ = p.Pick(ctx)
				}
			})
		})
	}
}
