package qoder

import (
	"context"
	"sync"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers/qoder/qauth"
)

func TestBridgeProxyURLConcurrentReadAndUpdate(t *testing.T) {
	bridge := NewBridge("pat", qauth.CN, "machine", "token", "type")
	start := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		<-start
		for index := 0; index < 1000; index++ {
			bridge.setProxyURL("http://proxy-a.example:8080")
			bridge.setProxyURL("http://proxy-b.example:8080")
		}
	}()
	go func() {
		defer wait.Done()
		<-start
		for index := 0; index < 1000; index++ {
			_ = bridge.proxyCtx(context.Background())
		}
	}()
	close(start)
	wait.Wait()
}
