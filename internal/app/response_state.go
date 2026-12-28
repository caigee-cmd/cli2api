package app

import (
	"context"
	"errors"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	apigateway "github.com/caigee-cmd/cli2api/internal/gateway"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

// gatewayResponseStateStore adapts the encrypted SQLite response-state store to
// the gateway's local interface. Gateway never imports store or runtime.
type gatewayResponseStateStore struct {
	store *sqlstore.Store
}

func (s gatewayResponseStateStore) LoadResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) ([]byte, bool, error) {
	if s.store == nil {
		return nil, false, errors.New("response state store unavailable")
	}
	state, err := s.store.GetResponseState(ctx, apiKeyID, sessionID, responseID)
	if errors.Is(err, sqlstore.ErrResponseStateNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return append([]byte(nil), state.Payload...), true, nil
}

func (s gatewayResponseStateStore) SaveResponseState(ctx context.Context, apiKeyID, sessionID, responseID string, payload []byte, ttl time.Duration) error {
	if s.store == nil {
		return errors.New("response state store unavailable")
	}
	err := s.store.PutResponseState(ctx, sqlstore.ResponseState{
		APIKeyID: apiKeyID, SessionID: sessionID, ResponseID: responseID,
		Payload: append([]byte(nil), payload...), TTL: ttl,
	})
	if errors.Is(err, sqlstore.ErrResponseStateTooLarge) {
		return &executor.PrepareError{Status: 413, Code: "response_state_too_large", Message: "response state exceeds size limit"}
	}
	return err
}

var _ apigateway.ResponseStateStore = gatewayResponseStateStore{}

const defaultGatewayResponseStateTTL = 24 * time.Hour

func (s gatewayResponseStateStore) DeleteResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) error {
	if s.store == nil {
		return errors.New("response state store unavailable")
	}
	_, err := s.store.DeleteResponseState(ctx, apiKeyID, sessionID, responseID)
	return err
}
