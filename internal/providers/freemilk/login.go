package freemilk

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

type loginPending struct {
	state       string
	verifier    string
	deviceID    string
	callbackURL string
	createdAt   time.Time
	done        bool
	failed      bool
	message     string
	credential  Credential
}

// StartLogin opens Google's sign-in page. The browser comes back to the
// loopback listener with an identity token, which is exchanged for a FreeMilk
// session on the next poll.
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
	deviceID, err := randomToken(16)
	if err != nil {
		return providers.LoginSession{}, err
	}
	deviceID = deviceID[:8] + "-" + deviceID[8:12] + "-4" + deviceID[13:16] + "-a" + deviceID[17:20] + "-" + deviceID[20:32]
	callbackURL, err := c.ensureCallback()
	if err != nil {
		return providers.LoginSession{}, err
	}
	c.mu.Lock()
	c.pending[accountID] = &loginPending{
		state:       state,
		verifier:    verifier,
		deviceID:    deviceID,
		callbackURL: callbackURL,
		createdAt:   time.Now(),
	}
	c.mu.Unlock()
	return providers.LoginSession{AuthURL: googleAuthURL(callbackURL, state, challenge), State: state}, nil
}

func (c *Client) PollLogin(ctx context.Context, accountID string) (bool, string, error) {
	c.mu.Lock()
	pending := c.pending[accountID]
	c.mu.Unlock()
	if pending == nil {
		return false, "", fmt.Errorf("login not started")
	}
	if time.Since(pending.createdAt) > loginPendingTTL {
		c.mu.Lock()
		delete(c.pending, accountID)
		c.mu.Unlock()
		return false, "", fmt.Errorf("login expired; start again")
	}
	c.mu.Lock()
	done := pending.done
	failed := pending.failed
	message := pending.message
	credential := pending.credential
	c.mu.Unlock()
	if failed {
		return false, "", fmt.Errorf("%s", firstNonEmpty(message, "login failed"))
	}
	if !done {
		return false, firstNonEmpty(message, "waiting for authorization"), nil
	}
	if err := c.finishCredential(ctx, accountID, credential); err != nil {
		return false, "", err
	}
	c.mu.Lock()
	delete(c.pending, accountID)
	c.mu.Unlock()
	return true, "login complete", nil
}

// CompleteLogin accepts a callback URL pasted from the browser when the
// loopback redirect cannot reach this process.
func (c *Client) CompleteLogin(ctx context.Context, accountID, callbackURL string) error {
	identityToken, state, err := parseCallback(callbackURL)
	if err != nil {
		return err
	}
	c.mu.Lock()
	pending := c.pending[accountID]
	c.mu.Unlock()
	if pending == nil {
		return fmt.Errorf("login not started")
	}
	if state != "" && pending.state != "" && state != pending.state {
		return fmt.Errorf("oauth state mismatch")
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return err
	}
	credential, err := c.exchangeGoogle(ctx, client, identityToken, pending.deviceID)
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

func (c *Client) ensureCallback() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listener != nil {
		if addr, ok := c.listener.Addr().(*net.TCPAddr); ok {
			return fmt.Sprintf("http://127.0.0.1:%d/callback", addr.Port), nil
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("freemilk callback listen: %w", err)
	}
	c.listener = listener
	auth.ServeLoopback(listener, "/callback", "FreeMilk", c.acceptCallback)
	addr := listener.Addr().(*net.TCPAddr)
	return fmt.Sprintf("http://127.0.0.1:%d/callback", addr.Port), nil
}

func (c *Client) acceptCallback(ctx context.Context, rawURL string) error {
	identityToken, state, err := parseCallback(rawURL)
	if err != nil {
		c.failPending(err.Error())
		return err
	}
	c.mu.Lock()
	var pending *loginPending
	for _, candidate := range c.pending {
		if candidate.done || candidate.failed {
			continue
		}
		if state != "" && candidate.state != "" && state != candidate.state {
			continue
		}
		pending = candidate
		pending.message = "authorization received"
		break
	}
	c.mu.Unlock()
	if pending == nil {
		return fmt.Errorf("no freemilk login is waiting")
	}
	client, err := c.httpClient(ctx, "")
	if err != nil {
		c.failPending(err.Error())
		return err
	}
	credential, err := c.exchangeGoogle(ctx, client, identityToken, pending.deviceID)
	if err != nil {
		c.failPending(err.Error())
		return err
	}
	c.mu.Lock()
	pending.credential = credential
	pending.done = true
	pending.message = "authorization received"
	c.mu.Unlock()
	return nil
}

func (c *Client) failPending(message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, pending := range c.pending {
		if pending.done || pending.failed {
			continue
		}
		pending.failed = true
		pending.message = message
		return
	}
}

func googleAuthURL(callbackURL, state, challenge string) string {
	query := url.Values{}
	query.Set("client_id", GoogleClientID)
	query.Set("redirect_uri", callbackURL)
	query.Set("response_type", "id_token")
	query.Set("scope", "openid email profile")
	query.Set("state", state)
	query.Set("nonce", challenge)
	query.Set("prompt", "select_account")
	return "https://accounts.google.com/o/oauth2/v2/auth?" + query.Encode()
}

func parseCallback(raw string) (identityToken, state string, err error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", fmt.Errorf("freemilk callback url is invalid")
	}
	values := parsed.Query()
	if parsed.Fragment != "" {
		fragment, fragmentErr := url.ParseQuery(parsed.Fragment)
		if fragmentErr == nil {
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
	identityToken = strings.TrimSpace(values.Get("id_token"))
	if identityToken == "" {
		return "", "", fmt.Errorf("freemilk callback has no identity token")
	}
	return identityToken, values.Get("state"), nil
}

func codeVerifier() (verifier, challenge string, err error) {
	verifier, err = randomToken(32)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

func randomToken(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}
