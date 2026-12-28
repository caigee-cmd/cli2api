package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/logs"
	"github.com/caigee-cmd/cli2api/internal/store"
)

// TestGatewayLoopbackProfile complements the in-memory benchmark with a real
// loopback client and the asynchronous SQLite ledger. No remote credentials or
// live endpoints. Set CLI2API_PROFILE_REQUESTS to opt into the full matrix.
func TestGatewayLoopbackProfile(t *testing.T) {
	n, err := strconv.Atoi(os.Getenv("CLI2API_PROFILE_REQUESTS"))
	if err != nil || n < 16 {
		t.Skip("set CLI2API_PROFILE_REQUESTS >= 16 to run the loopback matrix")
	}
	for _, accounts := range []int{1, 4, 8} {
		for _, concurrency := range []int{1, 4, 16} {
			for _, scenario := range []string{"short", "context", "stream", "slow", "cancel", "dashboard"} {
				t.Run(fmt.Sprintf("a%d/c%d/%s", accounts, concurrency, scenario), func(t *testing.T) {
					profileLoopback(t, n, accounts, concurrency, scenario)
				})
			}
		}
	}
}

func profileLoopback(t *testing.T, n, accounts, concurrency int, scenario string) {
	t.Helper()
	db, err := store.OpenStore(filepath.Join(t.TempDir(), "bench.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	recorder := logs.NewRequestRecorder(db)
	defer recorder.Close()
	chunks, input := 4, "hi"
	switch scenario {
	case "context":
		input = strings.Repeat("x", 128<<10)
	case "stream", "slow", "cancel":
		chunks = 200
	}
	body := `{"model":"m","stream":true,"messages":[{"role":"user","content":"` + input + `"}]}`
	upstream := &benchUpstream{sse: ": heartbeat\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" + benchOpenAISSE(chunks)}
	s := newBenchServer(accounts, upstream)
	s.Gateway.Logs, s.Gateway.Recorder = recorder, recorder
	s.Gateway.Executor.OnAttempt = recorder.Attempt
	s.Gateway.Executor.OnInFlightAcquire = recorder.BindAccount
	s.Gateway.Executor.OnInFlightRelease = recorder.UnbindAccount
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	client := server.Client()
	client.Timeout = 20 * time.Second
	url := server.URL + endpoint.ChatCompletionsPath
	first, total := make([]time.Duration, n), make([]time.Duration, n)
	var next atomic.Int64
	var wg sync.WaitGroup
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	idle := runtime.NumGoroutine()
	var startCPU, endCPU syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &startCPU); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for range concurrency {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if scenario == "dashboard" && i%16 == 0 {
					if _, err := recorder.Stats(t.Context(), logs.StatsQuery{Hours: 24}); err != nil {
						t.Error(err)
					}
					if _, err := recorder.Usage(t.Context(), logs.StatsQuery{Hours: 24}); err != nil {
						t.Error(err)
					}
				}
				begin := time.Now()
				elapsed, err := timeFirstContent(t.Context(), client, url, body, scenario, begin)
				if err != nil {
					t.Error(err)
					return
				}
				first[i], total[i] = elapsed, time.Since(begin)
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	server.Close()
	recorder.Close()
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &endCPU); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	var rows, terminal int
	if err := db.DB().QueryRow(`SELECT COUNT(*), COALESCE(SUM(finished_at IS NOT NULL),0) FROM request_logs`).Scan(&rows, &terminal); err != nil {
		t.Fatal(err)
	}
	dropped := recorder.DroppedAttempts() + recorder.DroppedAuxiliaryDetails()
	if rows != n || terminal != n || dropped != 0 || len(recorder.PersistFailures()) != 0 {
		t.Fatalf("rows=%d terminal=%d want=%d drops=%d failures=%d", rows, terminal, n, dropped, len(recorder.PersistFailures()))
	}
	slices.Sort(first)
	slices.Sort(total)
	cpu := endCPU.Utime.Nano() + endCPU.Stime.Nano() - startCPU.Utime.Nano() - startCPU.Stime.Nano()
	t.Logf("n=%d req/s=%.1f first-content-us=%d/%d/%d total-us=%d/%d/%d cpu-ms=%.1f peak-rss-kib=%d B/op=%d allocs/op=%d goroutines=%d/%d dropped=%d", n, float64(n)/elapsed.Seconds(),
		benchPercentile(first, 50).Microseconds(), benchPercentile(first, 95).Microseconds(), benchPercentile(first, 99).Microseconds(),
		benchPercentile(total, 50).Microseconds(), benchPercentile(total, 95).Microseconds(), benchPercentile(total, 99).Microseconds(),
		float64(cpu)/1e6, endCPU.Maxrss, (after.TotalAlloc-before.TotalAlloc)/uint64(n), (after.Mallocs-before.Mallocs)/uint64(n), idle, runtime.NumGoroutine(), dropped)
}

func timeFirstContent(ctx context.Context, client *http.Client, url, body, scenario string, start time.Time) (time.Duration, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+benchGatewayKey)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("chat status %d", resp.StatusCode)
	}
	scan := bufio.NewScanner(resp.Body)
	for scan.Scan() {
		line, ok := strings.CutPrefix(scan.Text(), "data: ")
		if !ok {
			continue
		}
		var event struct {
			Choices []struct{ Delta struct{ Content string } }
		}
		if json.Unmarshal([]byte(line), &event) != nil || len(event.Choices) == 0 || event.Choices[0].Delta.Content == "" {
			continue
		}
		first := time.Since(start)
		switch scenario {
		case "cancel":
			cancel()
			return first, nil
		case "slow":
			time.Sleep(5 * time.Millisecond)
		}
		_, err := io.Copy(io.Discard, resp.Body)
		return first, err
	}
	return 0, fmt.Errorf("no content event: %v", scan.Err())
}
