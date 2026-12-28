package providers

import (
	"strings"
	"sync"
)

// Registry holds runtime adapters keyed by provider family. Descriptors stay
// static; adapters own upstream protocol behavior.
type Registry struct {
	mu       sync.RWMutex
	adapters map[string]Adapter
}

func NewRegistry() *Registry {
	return &Registry{adapters: map[string]Adapter{}}
}

func canonicalProviderID(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "muse" {
		return "meta"
	}
	return id
}

func (r *Registry) Register(adapter Adapter) {
	id := canonicalProviderID(adapter.ID)
	if r == nil || id == "" {
		return
	}
	adapter.ID = id
	r.mu.Lock()
	r.adapters[id] = adapter
	r.mu.Unlock()
}

func (r *Registry) Get(providerID string) (Adapter, bool) {
	if r == nil {
		return Adapter{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	adapter, ok := r.adapters[canonicalProviderID(providerID)]
	return adapter, ok
}

// IDs returns the registered adapter IDs in arbitrary map order. Used by
// assembly guards and protocol-matrix tests.
func (r *Registry) IDs() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.adapters))
	for id := range r.adapters {
		out = append(out, id)
	}
	return out
}
