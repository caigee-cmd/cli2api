// Package registry is the single Spec snapshot + availability check (D12).
package registry

import (
	"fmt"
	"log"
	"sync"

	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

// Snapshot is an immutable view of Specs plus which IDs can serve traffic.
type Snapshot struct {
	Specs         map[string]providerspec.Spec
	Serviceable   map[string]bool // false → hide from /v1/models ads
	Unserviceable []string
}

// Registry holds Specs and serviceability.
type Registry struct {
	mu    sync.RWMutex
	specs map[string]providerspec.Spec
	ready map[string]bool
}

// New returns an empty registry.
func New() *Registry {
	return &Registry{specs: map[string]providerspec.Spec{}, ready: map[string]bool{}}
}

// UpsertSpec stores a Spec.
func (r *Registry) UpsertSpec(s providerspec.Spec) error {
	if err := s.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.specs[s.ID] = s
	if _, ok := r.ready[s.ID]; !ok {
		r.ready[s.ID] = true
	}
	return nil
}

// SetServiceable marks whether a provider can currently serve.
func (r *Registry) SetServiceable(id string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ready[id] = ok
}

// Snapshot copies current state and logs unserviceable ads.
func (r *Registry) Snapshot() Snapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := Snapshot{
		Specs:       make(map[string]providerspec.Spec, len(r.specs)),
		Serviceable: make(map[string]bool, len(r.specs)),
	}
	for id, s := range r.specs {
		out.Specs[id] = s
		ready := r.ready[id]
		out.Serviceable[id] = ready
		if !ready {
			out.Unserviceable = append(out.Unserviceable, id)
			log.Printf("[registry] provider %q advertised but unserviceable", id)
		}
	}
	return out
}

// ValidateStartup fails if any Spec is registered with empty regions.
func (r *Registry) ValidateStartup() error {
	snap := r.Snapshot()
	for id, s := range snap.Specs {
		if len(s.Regions) == 0 {
			return fmt.Errorf("registry: %s has no regions", id)
		}
	}
	return nil
}
