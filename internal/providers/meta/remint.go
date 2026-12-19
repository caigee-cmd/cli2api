package meta

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// forceRemint exchanges the stored DCA token for a fresh LLM API key.
// failedBearer is the chat Bearer that got 401/403; if a peer already rotated
// past it under the remint lock, reuse the stored credential instead of minting
// again. Key-only credentials (no dca_token) cannot remint.
func (c *Client) forceRemint(ctx context.Context, accountID, failedBearer string) (Credential, error) {
	unlock, err := lockRemint(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	defer unlock()

	latest, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	failedBearer = strings.TrimSpace(failedBearer)
	if failedBearer != "" {
		current := strings.TrimSpace(latest.Bearer())
		if current != "" && current != failedBearer {
			return latest, nil
		}
	}
	dca := strings.TrimSpace(latest.DCAToken)
	if dca == "" {
		return Credential{}, fmt.Errorf("meta credential cannot remint without dca_token")
	}
	minted, err := c.mintAPIKey(ctx, accountID, dca)
	if err != nil {
		return Credential{}, err
	}
	updated := applyMinted(latest, minted, c.now())
	if err := c.saveCredential(ctx, accountID, updated); err != nil {
		return Credential{}, err
	}
	return updated, nil
}

func applyMinted(cred Credential, minted mintedKeyResponse, now time.Time) Credential {
	cred.APIKey = strings.TrimSpace(minted.APIKey)
	// Refuse to persist a mint base_url that fails the same host/scheme checks
	// as ValidateCredential (link-local / metadata / non-https).
	if base := safeMintBase(minted.BaseURL); base != "" {
		cred.BaseURL = base
	}
	if email := strings.TrimSpace(minted.UserEmail); email != "" {
		cred.Email = email
	}
	if name := strings.TrimSpace(minted.UserFullName); name != "" {
		cred.Name = name
	}
	if tier := strings.TrimSpace(minted.SubsTierName); tier != "" {
		cred.SubsTierName = tier
	}
	if id := strings.TrimSpace(minted.SubsTierID); id != "" {
		cred.SubsTierID = id
	}
	cred.IsSubsActive = minted.IsSubsActive
	cred.LastRefresh = formatRFC3339(now)
	// Minted chat keys do not carry an independent expiry; keep DCA expiry on
	// dca_expired / dca_expires_at and clear the ambiguous Expired field so
	// operators do not treat the usable key as expired with the DCA clock.
	cred.Expired = ""
	if cred.Format == "" {
		cred.Format = CredentialFormatOAuth
	}
	return cred
}

func canRemint(cred Credential) bool {
	return strings.TrimSpace(cred.DCAToken) != ""
}

func isAuthStatus(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

type remintLock struct {
	gate chan struct{}
	refs int
}

var remintLocks = struct {
	sync.Mutex
	accounts map[string]*remintLock
}{accounts: map[string]*remintLock{}}

func lockRemint(ctx context.Context, id string) (func(), error) {
	if strings.TrimSpace(id) == "" {
		return func() {}, nil
	}
	remintLocks.Lock()
	entry := remintLocks.accounts[id]
	if entry == nil {
		entry = &remintLock{gate: make(chan struct{}, 1)}
		remintLocks.accounts[id] = entry
	}
	entry.refs++
	remintLocks.Unlock()
	release := func() {
		remintLocks.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(remintLocks.accounts, id)
		}
		remintLocks.Unlock()
	}
	select {
	case entry.gate <- struct{}{}:
		return func() { <-entry.gate; release() }, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}
