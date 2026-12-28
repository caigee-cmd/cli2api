package control

import "github.com/caigee-cmd/cli2api/internal/events"

// Services is the console application surface assembled by app.New.
type Services struct {
	Accounts     *Accounts
	Provider     *ProviderSettings
	Keys         *Keys
	Settings     *Settings
	Backup       *Backup
	Catalog      *Catalog
	Aggregations *Aggregations

	runtime Runtime
}

func New(runtime Runtime) *Services {
	return NewWithKeys(runtime, nil)
}

// NewWithKeys assembles the console services with an injected Keys manager.
// A nil keys argument keeps the historical New behavior and builds the legacy
// store-backed manager from runtime.Store().
func NewWithKeys(runtime Runtime, keys *Keys) *Services {
	if runtime == nil {
		return nil
	}
	store := runtime.Store()
	provider := NewProviderSettings(runtime)
	if keys == nil {
		keys = NewKeys(store)
	}
	return &Services{
		Accounts:     NewAccounts(runtime),
		Provider:     provider,
		Keys:         keys,
		Settings:     NewSettings(store),
		Backup:       NewBackup(store),
		Aggregations: NewAggregations(store, provider),
		runtime:      runtime,
	}
}

// eventSource is implemented by the runtime manager. Test runtimes that only
// satisfy Runtime keep working; the events stream is simply closed.
type eventSource interface {
	SubscribeEvents(lastSeq uint64) (<-chan events.Event, func())
}

// SubscribeEvents exposes the runtime state-change stream to the console SSE
// handler. A missing source returns a closed channel.
func (s *Services) SubscribeEvents(lastSeq uint64) (<-chan events.Event, func()) {
	if s == nil || s.runtime == nil {
		ch := make(chan events.Event)
		close(ch)
		return ch, func() {}
	}
	source, ok := s.runtime.(eventSource)
	if !ok || source == nil {
		ch := make(chan events.Event)
		close(ch)
		return ch, func() {}
	}
	return source.SubscribeEvents(lastSeq)
}
