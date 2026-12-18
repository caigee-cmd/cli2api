package transport

import (
	"container/list"
	"net/http"
	"strings"
	"sync"
)

// maxCachedTransports bounds the cache. Without a limit, every distinct proxy
// URL (global or per-account) would keep an http.Transport alive forever,
// pinning its idle connections and proxy credentials even after the operator
// stops using that proxy. 32 comfortably covers realistic account counts while
// keeping reuse for the working set.
const maxCachedTransports = 32

// transportEntry is one cache slot: the key is stored alongside the transport
// so eviction can delete the map entry without a reverse lookup.
type transportEntry struct {
	raw       string
	transport *http.Transport
}

// TransportCache memoizes transports by proxy setting so repeated requests
// reuse the same connection pool (and HTTP CONNECT tunnel) instead of dialing
// and handshaking again. http.Transport is safe for concurrent use. It is a
// bounded LRU: the least-recently-used entry is evicted (and its idle
// connections closed) once maxCachedTransports is exceeded.
//
// Owned by core/transport (Factory); Parse/NewTransport live in this package.
type TransportCache struct {
	mu         sync.Mutex
	transports map[string]*list.Element
	order      *list.List // most-recently-used at the front
}

// Get returns a cached transport for raw, building one lazily. An empty raw
// value yields (nil, nil) so callers keep their existing/default transport.
func (c *TransportCache) Get(raw string) (*http.Transport, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.transports == nil {
		c.transports = make(map[string]*list.Element, maxCachedTransports)
	}
	if c.order == nil {
		c.order = list.New()
	}
	if element, ok := c.transports[raw]; ok {
		c.order.MoveToFront(element)
		return element.Value.(*transportEntry).transport, nil
	}

	built, err := NewTransport(raw)
	if err != nil {
		return nil, err
	}
	if built == nil {
		return nil, nil
	}
	c.transports[raw] = c.order.PushFront(&transportEntry{raw: raw, transport: built})
	c.evictLocked()
	return built, nil
}

// evictLocked drops least-recently-used entries until the cache is within
// capacity, closing their idle connections so old proxy tunnels do not linger.
func (c *TransportCache) evictLocked() {
	for c.order.Len() > maxCachedTransports {
		back := c.order.Back()
		if back == nil {
			return
		}
		entry := back.Value.(*transportEntry)
		c.order.Remove(back)
		delete(c.transports, entry.raw)
		entry.transport.CloseIdleConnections()
	}
}

// CloseIdleConnections closes idle connections on every cached transport.
func (c *TransportCache) CloseIdleConnections() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.order == nil {
		return
	}
	for element := c.order.Front(); element != nil; element = element.Next() {
		element.Value.(*transportEntry).transport.CloseIdleConnections()
	}
}
