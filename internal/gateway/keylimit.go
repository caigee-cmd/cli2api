package gateway

import (
	"errors"
	"net/http"
	"sync"

	"github.com/caigee-cmd/cli2api/internal/auth"
)

// KeyInFlight tracks concurrent chat requests per named API key. The cap is
// read from the authenticated identity on each acquire, so an edit takes
// effect on the next request without restarting. Console traffic is not
// counted. Counts live in memory and reset on process restart, same as
// account in-flight slots.
type KeyInFlight struct {
	mu    sync.Mutex
	count map[string]int
}

func (k *KeyInFlight) acquire(identity auth.Identity) bool {
	if identity.Kind != auth.KindKey || identity.MaxInFlight <= 0 || identity.KeyID == "" {
		return true
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.count == nil {
		k.count = map[string]int{}
	}
	if k.count[identity.KeyID] >= identity.MaxInFlight {
		return false
	}
	k.count[identity.KeyID]++
	return true
}

func (k *KeyInFlight) release(identity auth.Identity) {
	if identity.Kind != auth.KindKey || identity.MaxInFlight <= 0 || identity.KeyID == "" {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.count == nil {
		return
	}
	if k.count[identity.KeyID] <= 1 {
		delete(k.count, identity.KeyID)
		return
	}
	k.count[identity.KeyID]--
}

var errKeyConcurrencyLimited = errors.New("API key concurrency limit reached")

// keySlotHooks gives Prepare a gate after pure validation and before side
// effects. The handler defers release before calling Prepare, keeping the
// slot through dispatch and response writing (including a stream body).
func (h *Handler) keySlotHooks(r *http.Request) (reserve func() error, release func()) {
	identity := h.requestIdentity(r)
	limits := h.KeyLimits
	held := false
	return func() error {
			if limits != nil && !held {
				if !limits.acquire(identity) {
					return errKeyConcurrencyLimited
				}
				held = true
			}
			return nil
		}, func() {
			if held {
				limits.release(identity)
				held = false
			}
		}
}

func writeKeyConcurrencyLimited(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeErr(w, http.StatusTooManyRequests, "rate_limit", errKeyConcurrencyLimited.Error())
}

func writeAnthropicKeyConcurrencyLimited(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeAnthropicError(w, http.StatusTooManyRequests, "rate_limit_error", errKeyConcurrencyLimited.Error())
}
