package stream

import (
	"bufio"
	"io"
	"sync"
)

const scanBufCap = 64 * 1024

// Oversized buffers (Scanner grew toward MaxLineSize) are dropped instead of
// retained so one large SSE line cannot pin multi-megabyte slabs in the pool.
const scanBufRetainCap = 256 * 1024

var scanBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 0, scanBufCap)
		return &buf
	},
}

// AcquireScanBuf returns a reusable SSE scanner buffer (len 0, typically 64KiB cap).
func AcquireScanBuf() *[]byte {
	return scanBufPool.Get().(*[]byte)
}

// ReleaseScanBuf returns a buffer to the pool after Scan completes.
func ReleaseScanBuf(buf *[]byte) {
	if buf == nil {
		return
	}
	if cap(*buf) == 0 || cap(*buf) > scanBufRetainCap {
		return
	}
	*buf = (*buf)[:0]
	scanBufPool.Put(buf)
}

// NewScanner wraps bufio.NewScanner with a pooled 64KiB start buffer. Call the
// returned release func after Scan completes (typically via defer).
func NewScanner(r io.Reader, maxLine int) (*bufio.Scanner, func()) {
	buf := AcquireScanBuf()
	scanner := bufio.NewScanner(r)
	if maxLine <= 0 {
		maxLine = scanBufRetainCap
	}
	scanner.Buffer(*buf, maxLine)
	return scanner, func() { ReleaseScanBuf(buf) }
}
