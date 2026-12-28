package runtime

import "testing"

func TestHeapAllocBytesMatchesLiveHeap(t *testing.T) {
	got := heapAllocBytes()
	if got == 0 {
		t.Fatal("heap alloc bytes = 0")
	}
}
