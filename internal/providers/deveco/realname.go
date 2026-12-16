package deveco

import (
	"context"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

const (
	realNameRequiredMessage   = "Complete HUAWEI real-name authentication and retry in 30 seconds."
	realNameUnverifiedMessage = "Unable to verify HUAWEI real-name status. Check your network and retry in 30 seconds."
)

// realNameGate returns nil when the account may proceed, else an error that
// explains the refusal. A verified account (cached is_real_name true) pays no
// extra round-trip; an unverified account re-checks via the jwtToken check
// (refresh:true returns realName) and is refused with 403 if still unverified.
//
// Verdicts are cached 30s per (uid, accessToken).
func (c *Client) realNameGate(ctx context.Context, accountID string, credential Credential) error {
	if credential.IsRealName {
		return nil
	}
	if strings.TrimSpace(credential.JWTToken) == "" {
		// No way to check: do not block on an unverifiable account.
		return nil
	}
	key := credential.UserID + "\x00" + credential.AccessToken
	if message, ok := c.realNameVer(idKey(key)); ok {
		if message == "" {
			return nil
		}
		return &providers.Error{Kind: accounts.KindInvalidRequest, Status: 403, Message: message}
	}
	info, err := c.checkJWTToken(ctx, accountID, credential.JWTToken, true)
	if err != nil || !info.Status || info.UserInfo == nil {
		// Could not tell: refuse with the "unable to verify" message once.
		c.realNameSet(key, realNameUnverifiedMessage)
		return &providers.Error{Kind: accounts.KindInvalidRequest, Status: 403, Message: realNameUnverifiedMessage}
	}
	verified := parseBoolLoose(info.UserInfo.RealName)
	if verified {
		c.realNameClear(key)
		credential.IsRealName = true
		_ = c.saveCredential(ctx, accountID, credential)
		return nil
	}
	c.realNameSet(key, realNameRequiredMessage)
	return &providers.Error{Kind: accounts.KindInvalidRequest, Status: 403, Message: realNameRequiredMessage}
}

func idKey(key string) string { return key }

// realName helpers on the Client's single-entry verdict cache. They are thin
// wrappers so the gate reads linearly.
func (c *Client) realNameVer(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.realName.key != key {
		return "", false
	}
	if time.Now().Unix() > c.realName.expiresAt {
		return "", false
	}
	return c.realName.message, true
}

func (c *Client) realNameSet(key, message string) {
	c.mu.Lock()
	c.realName = verdictCache{key: key, expiresAt: time.Now().Add(realNameVerdictTTL).Unix(), message: message}
	c.mu.Unlock()
}

func (c *Client) realNameClear(key string) {
	c.mu.Lock()
	if c.realName.key == key {
		c.realName = verdictCache{}
	}
	c.mu.Unlock()
}
