package executor

import (
	"fmt"
	"testing"
)

func benchPoolLookupPool(n int) *Pool {
	p := NewPool(nil, nil)
	for i := 0; i < n; i++ {
		p.Upsert(Item{ID: fmt.Sprintf("acc-%02d", i), Provider: "qoder", Region: "global", MaxInFlight: 100})
	}
	return p
}

func BenchmarkPoolAcquireRelease64(b *testing.B) {
	p := benchPoolLookupPool(64)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !p.Acquire("acc-63") {
			b.Fatal("acquire failed")
		}
		p.Release("acc-63")
	}
}

func BenchmarkPoolMarkOK64(b *testing.B) {
	p := benchPoolLookupPool(64)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p.MarkOK("acc-63", "glm-5.3")
	}
}
