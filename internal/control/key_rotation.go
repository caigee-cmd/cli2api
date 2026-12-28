package control

import (
	"context"
	"fmt"
	"sync"
)

// KeyRotation serializes persistence, live authentication publication and worker reload.
type KeyRotation struct {
	Keys     *Keys
	Accounts *Accounts
	Mu       *sync.Mutex
	Generate func() (string, error)
	Publish  func(string)
}

func (s *KeyRotation) Rotate(ctx context.Context) (string, error) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	secret, err := s.Generate()
	if err != nil {
		return "", err
	}
	previous, hadPrevious, _ := s.Keys.ConsoleSecret(ctx, proxyAPIKeySecret)
	// Reload workers first: a failed reload leaves the persisted secret and the
	// live verifier untouched, so the operator keeps working with the old key
	// instead of being locked out with a new one the browser never saw.
	if err = s.Accounts.ReplaceProxyAPIKey(ctx, secret); err != nil {
		return "", err
	}
	if err = s.Keys.SetConsoleSecret(ctx, proxyAPIKeySecret, secret); err != nil {
		if hadPrevious {
			if rollbackErr := s.Accounts.ReplaceProxyAPIKey(ctx, previous); rollbackErr != nil {
				return "", fmt.Errorf("persist rotated console key: %w (runtime rollback failed: %v)", err, rollbackErr)
			}
		}
		return "", err
	}
	s.Publish(secret)
	return secret, nil
}
