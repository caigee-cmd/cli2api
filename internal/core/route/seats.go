package route

import (
	"sort"
)

// SeatStrategy is the aggregation seat-ordering vocabulary (mirrors accounts
// aggregation strategies used for cross-seat walk).
type SeatStrategy string

const (
	SeatPriority           SeatStrategy = "priority"
	SeatOrdered            SeatStrategy = "ordered"
	SeatFillFirst          SeatStrategy = "fill-first"
	SeatWeightedRoundRobin SeatStrategy = "weighted-round-robin"
	SeatLeastBusy          SeatStrategy = "least-busy"
	SeatFEFO               SeatStrategy = "fefo"
	SeatAdaptive           SeatStrategy = "adaptive"
	SeatRoundRobin         SeatStrategy = "round-robin" // legacy alias → WRR
)

// SeatMetric is a dispatch seat snapshot for ordering. Live Pool/Item details
// stay in executor; only the scalars needed to rank seats cross the boundary.
type SeatMetric struct {
	Index          int // caller slot; preserved through OrderSeats
	ID             string
	RotationKey    string // stable WRR key; defaults to ID
	Priority       int
	Weight         int
	InFlight       int
	ExpiryUnix     int64
	ExpiryOK       bool
	AdaptiveWeight float64
}

// SeatOrderOptions configures WRR rotation and adaptive sampling.
type SeatOrderOptions struct {
	RotateKey   string
	Advance     bool
	RotateIDs   func(key string, ids []string, advance bool) []string
	RandFloat64 func() float64
}

// OrderSeats returns seats in failover-try order for the aggregation strategy.
func OrderSeats(strategy SeatStrategy, seats []SeatMetric, opts SeatOrderOptions) []SeatMetric {
	if len(seats) <= 1 {
		return append([]SeatMetric(nil), seats...)
	}
	out := append([]SeatMetric(nil), seats...)
	switch normalizeSeatStrategy(strategy) {
	case SeatFillFirst:
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Weight != out[j].Weight {
				return out[i].Weight > out[j].Weight
			}
			return out[i].ID < out[j].ID
		})
	case SeatWeightedRoundRobin:
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Weight != out[j].Weight {
				return out[i].Weight > out[j].Weight
			}
			return out[i].ID < out[j].ID
		})
		return rotateSeatMetrics(out, opts)
	case SeatLeastBusy:
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].InFlight != out[j].InFlight {
				return out[i].InFlight < out[j].InFlight
			}
			if out[i].Priority != out[j].Priority {
				return out[i].Priority < out[j].Priority
			}
			return out[i].ID < out[j].ID
		})
	case SeatFEFO:
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].ExpiryOK != out[j].ExpiryOK {
				return out[i].ExpiryOK
			}
			if out[i].ExpiryOK && out[i].ExpiryUnix != out[j].ExpiryUnix {
				return out[i].ExpiryUnix < out[j].ExpiryUnix
			}
			return out[i].Priority < out[j].Priority
		})
	case SeatAdaptive:
		return orderSeatsAdaptive(out, opts.RandFloat64)
	default:
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Priority != out[j].Priority {
				return out[i].Priority < out[j].Priority
			}
			return out[i].ID < out[j].ID
		})
	}
	return out
}

// WalkSeats tries seats in order. allowFallbacks=false locks to the first seat.
// isMiss reports selection-phase misses that should continue the walk; other
// errors abort. Returns the first non-miss error, or tryMiss if every seat missed.
func WalkSeats[T any](order []T, allowFallbacks bool, try func(T) error, isMiss func(error) bool, tryMiss error) error {
	if !allowFallbacks && len(order) > 1 {
		order = order[:1]
	}
	var first error
	for _, seat := range order {
		err := try(seat)
		if err == nil {
			return nil
		}
		if first == nil {
			first = err
		}
		if !isMiss(err) {
			return err
		}
	}
	if first != nil {
		return first
	}
	return tryMiss
}

func normalizeSeatStrategy(s SeatStrategy) SeatStrategy {
	switch s {
	case SeatOrdered:
		return SeatPriority
	case SeatRoundRobin:
		return SeatWeightedRoundRobin
	default:
		return s
	}
}

func rotateSeatMetrics(seats []SeatMetric, opts SeatOrderOptions) []SeatMetric {
	if opts.RotateIDs == nil || len(seats) <= 1 {
		return seats
	}
	base := make([]string, len(seats))
	count := map[string]int{}
	for i, s := range seats {
		key := s.RotationKey
		if key == "" {
			key = s.ID
		}
		base[i] = key
		count[key]++
	}
	ids := make([]string, len(seats))
	byID := make(map[string]SeatMetric, len(seats))
	dup := map[string]int{}
	for i, s := range seats {
		id := base[i]
		if count[id] > 1 {
			n := dup[id]
			dup[id]++
			id = id + "#" + itoa(n)
		}
		ids[i] = id
		byID[id] = s
	}
	rotated := opts.RotateIDs(opts.RotateKey, ids, opts.Advance)
	out := make([]SeatMetric, 0, len(rotated))
	for _, id := range rotated {
		out = append(out, byID[id])
	}
	return out
}

func orderSeatsAdaptive(seats []SeatMetric, randFloat func() float64) []SeatMetric {
	weights := make([]float64, len(seats))
	total := 0.0
	for i, s := range seats {
		w := s.AdaptiveWeight
		if w <= 0 {
			w = 0.01
		}
		weights[i] = w
		total += w
	}
	if total <= 0 {
		return seats
	}
	weights = ApplyExploreFloor(weights)
	rolls := make([]float64, len(weights))
	for i := range rolls {
		if randFloat != nil {
			rolls[i] = randFloat()
		} else {
			rolls[i] = float64(i+1) / float64(len(rolls)+1)
		}
	}
	order := WeightedOrderWithoutReplacement(weights, rolls)
	out := make([]SeatMetric, 0, len(order))
	for _, idx := range order {
		out = append(out, seats[idx])
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
