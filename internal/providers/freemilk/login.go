package freemilk

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

type loginPending struct {
	state     string
	verifier  string
	deviceID  string
	createdAt time.Time
}

// StartLogin returns the same Google authorization request the FreeMilk app
// opens: an authorization code with S256 PKCE and the redirect URI registered
// for the app's Google client. That redirect is a custom scheme, so no local
// listener can receive it, and on a server 127.0.0.1 is not the operator's
// browser anyway. The operator copies the redirect URL (it carries code and
// state) and pastes it back; CompleteLogin finishes the exchange.
func (c *Client) StartLogin(ctx context.Context, accountID string) (providers.LoginSession, error) {
	_ = ctx
	verifier, challenge, err := codeVerifier()
	if err != nil {
		return providers.LoginSession{}, err
	}
	state, err := randomToken(16)
	if err != nil {
		return providers.LoginSession{}, err
	}
	deviceID, err := newDeviceID()
	if err != nil {
		return providers.LoginSession{}, err
	}
	c.mu.Lock()
	c.pending[accountID] = &loginPending{
		state:     state,
		verifier:  verifier,
		deviceID:  deviceID,
		createdAt: time.Now(),
	}
	c.mu.Unlock()
	return providers.LoginSession{AuthURL: googleAuthURL(state, challenge), State: state}, nil
}

// PollLogin only reports whether the pending login is still alive. The login
// completes through CompleteLogin, never through polling.
func (c *Client) PollLogin(ctx context.Context, accountID string) (bool, string, error) {
	_ = ctx
	c.mu.Lock()
	defer c.mu.Unlock()
	pending := c.pending[accountID]
	if pending == nil {
		return false, "", fmt.Errorf("login not started")
	}
	if time.Since(pending.createdAt) > loginPendingTTL {
		delete(c.pending, accountID)
		return false, "", fmt.Errorf("login expired; start again")
	}
	return false, "sign in with Google, then paste the com.googleusercontent.apps…:/oauth2callback?code=… URL", nil
}

// CompleteLogin accepts the custom-scheme redirect URL copied from the
// browser, exchanges the code with the pending PKCE verifier, and stores the
// FreeMilk session on the account.
func (c *Client) CompleteLogin(ctx context.Context, accountID, callbackURL string) error {
	code, state, err := parseCallback(callbackURL)
	if err != nil {
		return err
	}
	c.mu.Lock()
	pending := c.pending[accountID]
	c.mu.Unlock()
	if pending == nil {
		return fmt.Errorf("login not started")
	}
	if time.Since(pending.createdAt) > loginPendingTTL {
		c.mu.Lock()
		delete(c.pending, accountID)
		c.mu.Unlock()
		return fmt.Errorf("login expired; start again")
	}
	if state != pending.state {
		return fmt.Errorf("oauth state mismatch; use the URL from the latest sign-in")
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return err
	}
	credential, err := c.exchangeGoogle(ctx, client, code, pending.verifier, pending.deviceID)
	if err != nil {
		return err
	}
	if err := c.finishCredential(ctx, accountID, credential); err != nil {
		return err
	}
	c.mu.Lock()
	delete(c.pending, accountID)
	c.mu.Unlock()
	return nil
}

func googleAuthURL(state, challenge string) string {
	query := url.Values{}
	query.Set("client_id", GoogleClientID)
	query.Set("redirect_uri", GoogleRedirectURI)
	query.Set("response_type", "code")
	query.Set("scope", "openid email profile")
	query.Set("state", state)
	query.Set("code_challenge", challenge)
	query.Set("code_challenge_method", "S256")
	query.Set("access_type", "offline")
	query.Set("prompt", "select_account")
	return "https://accounts.google.com/o/oauth2/v2/auth?" + query.Encode()
}

func parseCallback(raw string) (code, state string, err error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", fmt.Errorf("freemilk callback url is invalid")
	}
	values := parsed.Query()
	if parsed.Fragment != "" {
		if fragment, fragmentErr := url.ParseQuery(parsed.Fragment); fragmentErr == nil {
			for key, list := range fragment {
				if _, exists := values[key]; !exists {
					values[key] = list
				}
			}
		}
	}
	if failure := values.Get("error"); failure != "" {
		return "", "", fmt.Errorf("freemilk login %s", failure)
	}
	code = strings.TrimSpace(values.Get("code"))
	if code == "" {
		return "", "", fmt.Errorf("freemilk callback has no authorization code")
	}
	return code, values.Get("state"), nil
}

func codeVerifier() (verifier, challenge string, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(raw)
	return verifier, codeChallenge(verifier), nil
}

func codeChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func newDeviceID() (string, error) {
	token, err := randomToken(16)
	if err != nil {
		return "", err
	}
	return token[:8] + "-" + token[8:12] + "-4" + token[13:16] + "-a" + token[17:20] + "-" + token[20:32], nil
}

func randomToken(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
