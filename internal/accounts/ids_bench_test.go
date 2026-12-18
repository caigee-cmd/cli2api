package accounts

import "testing"

func BenchmarkCanonicalModelID(b *testing.B) {
	const model = "DeepSeek_V4 Flash"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if CanonicalModelID(model) == "" {
			b.Fatal("empty")
		}
	}
}

func BenchmarkNormalizeModelName(b *testing.B) {
	const model = "glm-5.3"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if NormalizeModelName(model) == "" {
			b.Fatal("empty")
		}
	}
}
