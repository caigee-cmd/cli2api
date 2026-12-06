package freemilk

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

type loginPending struct {
	state      string
	verifier   string
	deviceID   string
	createdAt  time.Time
	done       bool
	failed     bool
	message    string
	credential Credential
}

// StartLogin opens the same Google authorization request the FreeMilk app
// opens: an authorization code with S256 PKCE, sent back to the redirect URI
// registered for the app's Google client.
func (c *Client) StartLogin(ctx context.Context, accountID string) (providers.LoginSession, error) {
	_ = ctx
	verifier, _, err := codeVerifier()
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
	if err := c.ensureCallback(); err != nil {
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
	port, err := c.callbackPort()
	if err != nil {
		return providers.LoginSession{}, err
	}
	authURL := fmt.Sprintf("http://127.0.0.1:%d/launch?state=%s", port, url.QueryEscape(state))
	return providers.LoginSession{AuthURL: authURL, State: state}, nil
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

// CompleteLogin accepts the callback URL copied from the browser when the
// custom-scheme redirect did not reach the local forwarder.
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
	if state != "" && pending.state != "" && state != pending.state {
		return fmt.Errorf("oauth state mismatch")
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

// ensureCallback serves the custom-scheme redirect on 127.0.0.1. The browser
// is sent there with a redirect to the registered app URI, and the page hands
// the authorization code back to this process.
func (c *Client) ensureCallback() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listener != nil {
		return nil
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("freemilk callback listen: %w", err)
	}
	c.listener = listener
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth2callback", c.oauthCallback)
	mux.HandleFunc("/launch", c.launchLogin)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	return nil
}

func (c *Client) callbackPort() (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	addr, ok := c.listener.Addr().(*net.TCPAddr)
	if !ok || addr == nil {
		return 0, fmt.Errorf("freemilk callback is not listening")
	}
	return addr.Port, nil
}

func (c *Client) launchLogin(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	c.mu.Lock()
	var pending *loginPending
	for _, candidate := range c.pending {
		if candidate.state == state && !candidate.done && !candidate.failed {
			pending = candidate
			break
		}
	}
	c.mu.Unlock()
	if pending == nil {
		http.Error(w, "login not started", http.StatusNotFound)
		return
	}
	http.Redirect(w, r, googleAuthURL(pending.state, codeChallenge(pending.verifier)), http.StatusFound)
}

func (c *Client) oauthCallback(w http.ResponseWriter, r *http.Request) {
	if err := c.acceptCallback(r.Context(), r.URL.String()); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>FreeMilk login</title><p>Login complete. You can close this tab.</p>`)
}

func (c *Client) acceptCallback(ctx context.Context, rawURL string) error {
	code, state, err := parseCallback(rawURL)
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
	verifier := ""
	deviceID := ""
	if pending != nil {
		verifier = pending.verifier
		deviceID = pending.deviceID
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
	credential, err := c.exchangeGoogle(ctx, client, code, verifier, deviceID)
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
