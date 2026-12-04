package quality

import (
	"sort"
	"sync"
)

// Outcome is one request's quality-relevant result. Zero values are treated
// as unobserved, so a partially populated outcome never biases an aggregate.
type Outcome struct {
	LatencyMs int
	TTFTMs    int
	TPS       float64
	OK        bool
	Errored   bool
	Lost      bool
}

// Sample is a thread-safe bounded ring of recent outcomes. It is in-memory
// only: a restart resets it, mirroring the live rate counter in logs. The
// capacity bounds memory; oldest observations are overwritten.
type Sample struct {
	mu   sync.Mutex
	cap  int
	ring []Outcome
	head int
	n    int
}

// NewSample returns a Sample holding at most capacity outcomes. A non-positive
// capacity falls back to 256.
func NewSample(capacity int) *Sample {
	if capacity <= 0 {
		capacity = 256
	}
	return &Sample{cap: capacity, ring: make([]Outcome, capacity)}
}

// Observe records one outcome.
func (s *Sample) Observe(o Outcome) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ring[s.head] = o
	s.head = (s.head + 1) % s.cap
	if s.n < s.cap {
		s.n++
	}
}

// Snapshot is the aggregated quality view over the sampled window.
type Snapshot struct {
	Requests    int
	OK          int
	Errored     int
	Lost        int
	SuccessRate float64
	ErrorRate   float64
	LossRate    float64
	LatencyP50  *int
	LatencyP95  *int
	TTFTP50     *int
	TTFTP95     *int
	AvgTPS      float64
}

// Snapshot reduces the ring to rates and nearest-rank percentiles. Nil
// percentiles mean no sample was observed for that series.
func (s *Sample) Snapshot() Snapshot {
	if s == nil {
		return Snapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	snap := Snapshot{Requests: s.n}
	if s.n == 0 {
		return snap
	}
	var latencies, ttfts []int
	var tpsSum float64
	for i := 0; i < s.n; i++ {
		o := s.ring[(s.head-1-i+s.cap)%s.cap]
		switch {
		case o.OK:
			snap.OK++
		case o.Errored:
			snap.Errored++
		}
		if o.Lost {
			snap.Lost++
		}
		if o.LatencyMs > 0 {
			latencies = append(latencies, o.LatencyMs)
		}
		if o.TTFTMs > 0 {
			ttfts = append(ttfts, o.TTFTMs)
		}
		if o.TPS > 0 {
			tpsSum += o.TPS
		}
	}
	snap.SuccessRate = ratio(snap.OK, snap.Requests)
	snap.ErrorRate = ratio(snap.Errored, snap.Requests)
	snap.LossRate = ratio(snap.Lost, snap.Requests)
	if len(latencies) > 0 {
		snap.LatencyP50 = percentile(latencies, 50)
		snap.LatencyP95 = percentile(latencies, 95)
	}
	if len(ttfts) > 0 {
		snap.TTFTP50 = percentile(ttfts, 50)
		snap.TTFTP95 = percentile(ttfts, 95)
	}
	if snap.Requests > 0 {
		snap.AvgTPS = tpsSum / float64(snap.Requests)
	}
	return snap
}

func ratio(numerator, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(numerator) / float64(total)
}

func percentile(values []int, rank int) *int {
	if len(values) == 0 {
		return nil
	}
	sorted := make([]int, len(values))
	copy(sorted, values)
	sort.Ints(sorted)
	if rank <= 0 {
		return &sorted[0]
	}
	if rank >= 100 {
		return &sorted[len(sorted)-1]
	}
	idx := rank * len(sorted) / 100
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	out := sorted[idx]
	return &out
}
