package executor

import (
	"context"
	"io"
	"strings"
	"testing"
)

// Synthetic upstream: a keep-alive comment, then a first data frame, then a
// long tail so the replay reader is actually drained like a real relay.
func probeBenchBody() string {
	var b strings.Builder
	b.WriteString(": keep-alive\n\n")
	b.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
	for i := 0; i < 400; i++ {
		b.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"token\"}}]}\n\n")
	}
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func BenchmarkProbeStreamBodyInline(b *testing.B) {
	body := probeBenchBody()
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rc, _, err := probeStreamBodyInline(ctx, io.NopCloser(strings.NewReader(body)))
		if err != nil {
			b.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			b.Fatal(err)
		}
		rc.Close()
	}
}

// A long completion: the probe buffer is also the relay's read buffer for the
// rest of the stream, so a smaller buffer must not cost more on big bodies.
func BenchmarkProbeStreamBodyInlineLong(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(probeBenchBody())
	for i := 0; i < 6000; i++ {
		sb.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"a longer token payload here\"}}]}\n\n")
	}
	body := sb.String()
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rc, _, err := probeStreamBodyInline(ctx, io.NopCloser(strings.NewReader(body)))
		if err != nil {
			b.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			b.Fatal(err)
		}
		rc.Close()
	}
}

// A first frame larger than the probe buffer must still be read whole:
// bufio.Reader.ReadString accumulates across fills, so buffer size is a
// performance knob only, never a correctness limit.
func TestProbeStreamBodyInlineLargeFirstFrame(t *testing.T) {
	big := strings.Repeat("x", 300*1024)
	body := ": keep-alive\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"" + big + "\"}}]}\n\ndata: [DONE]\n\n"
	rc, classified, err := probeStreamBodyInline(context.Background(), io.NopCloser(strings.NewReader(body)))
	if err != nil {
		t.Fatalf("large first frame: %v (classified=%+v)", err, classified)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Fatalf("replay lost bytes: got %d bytes, want %d", len(got), len(body))
	}
}
