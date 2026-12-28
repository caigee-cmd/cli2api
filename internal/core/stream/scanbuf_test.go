package stream

import (
	"strings"
	"testing"
)

func TestScanBufPoolReusesCapacity(t *testing.T) {
	a := AcquireScanBuf()
	if a == nil || cap(*a) < scanBufCap {
		t.Fatalf("acquire cap=%d want >= %d", cap(*a), scanBufCap)
	}
	*a = append(*a, make([]byte, 1024)...)
	ReleaseScanBuf(a)

	b := AcquireScanBuf()
	if len(*b) != 0 {
		t.Fatalf("reused buf len=%d want 0", len(*b))
	}
	if cap(*b) < scanBufCap {
		t.Fatalf("reused cap=%d want >= %d", cap(*b), scanBufCap)
	}
	ReleaseScanBuf(b)
}

func TestScanBufPoolDropsOversized(t *testing.T) {
	huge := make([]byte, 0, scanBufRetainCap+1)
	ReleaseScanBuf(&huge) // must not panic or retain
	got := AcquireScanBuf()
	if cap(*got) > scanBufRetainCap {
		t.Fatalf("pool retained oversized cap=%d", cap(*got))
	}
	ReleaseScanBuf(got)
}

func TestNewScannerReleasesBuffer(t *testing.T) {
	sc, release := NewScanner(strings.NewReader("a\n"), 1024)
	if sc == nil || release == nil {
		t.Fatal("nil scanner or release")
	}
	if !sc.Scan() || sc.Text() != "a" {
		t.Fatalf("scan = %q err=%v", sc.Text(), sc.Err())
	}
	release()
}
