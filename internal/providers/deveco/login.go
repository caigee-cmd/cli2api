package deveco

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// pendingLogin is the per-account login round held in Client.logins.
type pendingLogin struct {
	secret    string
	createdAt time.Time
	done      chan struct{}
	err       error
	closed    bool
}

func (p *pendingLogin) finish(err error) {
	if p.closed {
		return
	}
	p.err = err
	p.closed = true
	close(p.done)
}

// StartLogin creates a loopback listener and returns the Huawei authorization
// URL. The listener is bound to 127.0.0.1 on an ephemeral port; the callback
// path is /callback.
func (c *Client) StartLogin(ctx context.Context, accountID string) (providers.LoginSession, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return providers.LoginSession{}, fmt.Errorf("deveco login listener: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	secret := randomSecret()

	state := &pendingLogin{secret: secret, createdAt: time.Now(), done: make(chan struct{})}
	c.mu.Lock()
	if c.logins == nil {
		c.logins = map[string]*pendingLogin{}
	}
	if previous := c.logins[accountID]; previous != nil && !previous.closed {
		previous.finish(fmt.Errorf("superseded by a new login round"))
	}
	c.logins[accountID] = state
	c.mu.Unlock()

	auth.ServeLoopback(listener, "/callback", "DevEco Code", func(cbCtx context.Context, rawURL string) error {
		return c.handleLoginCallback(cbCtx, accountID, state, rawURL)
	})
	if err := ctx.Err(); err != nil {
		return providers.LoginSession{}, err
	}
	return providers.LoginSession{
		AuthURL: buildAuthURL(port, secret),
		State:   secret,
	}, nil
}

func buildAuthURL(port int, secret string) string {
	values := url.Values{}
	values.Set("port", fmt.Sprint(port))
	values.Set("appid", AppID)
	values.Set("code", secret)
	return Host + authApplyPath + "?" + values.Encode()
}

// PollLogin reports whether the round has finished and the credential stored.
func (c *Client) PollLogin(ctx context.Context, accountID string) (bool, string, error) {
	c.mu.Lock()
	state := c.logins[accountID]
	c.mu.Unlock()
	if state == nil {
		return false, "", fmt.Errorf("deveco login not started for account %s", accountID)
	}
	if time.Since(state.createdAt) > loginStateTTL {
		return false, "", fmt.Errorf("deveco login expired; start again")
	}
	select {
	case <-state.done:
		if state.err != nil {
			return false, "", state.err
		}
		return true, "login complete", nil
	default:
		return false, "waiting for browser authorization", nil
	}
}

// CompleteLogin accepts a callback URL pasted by the operator when the
// browser cannot reach the loopback listener.
func (c *Client) CompleteLogin(ctx context.Context, accountID, callbackURL string) error {
	c.mu.Lock()
	state := c.logins[accountID]
	c.mu.Unlock()
	if state == nil {
		return fmt.Errorf("deveco login not started for account %s", accountID)
	}
	if time.Since(state.createdAt) > loginStateTTL {
		return fmt.Errorf("deveco login expired; start again")
	}
	return c.handleLoginCallback(ctx, accountID, state, callbackURL)
}

// handleLoginCallback validates the callback, exchanges the ticket and
// persists the credential.
func (c *Client) handleLoginCallback(ctx context.Context, accountID string, state *pendingLogin, rawURL string) error {
	values, err := loginCallbackValues(rawURL)
	if err != nil {
		return err
	}
	code := strings.TrimSpace(values.Get("code"))
	if code == "" || code != state.secret {
		// A mismatched/missing secret is not our callback: do not complete it.
		return fmt.Errorf("deveco login callback code mismatch")
	}
	if quit := strings.TrimSpace(values.Get("quit")); quit == "true" || quit == "access_denied" {
		return fmt.Errorf("deveco login cancelled")
	}
	if site := strings.TrimSpace(values.Get("siteId")); site != "1" {
		// Reject this callback; the round stays open until its TTL so a later
		// correct callback can still complete it.
		return fmt.Errorf("deveco login unsupported region: only siteId 1 is supported")
	}
	tempToken := strings.TrimSpace(values.Get("tempToken"))
	if tempToken == "" {
		return fmt.Errorf("deveco login callback has no tempToken")
	}
	if err := c.completeLogin(ctx, accountID, tempToken); err != nil {
		return err
	}
	state.finish(nil)
	return nil
}

// loginCallbackValues extracts the login result fields from whatever the
// operator pasted. A browser on the same machine delivers them as the query
// string; on a deployed console the browser's redirect to 127.0.0.1 never
// reaches this process, so the operator copies the callback from DevTools
// instead. Accept all of those shapes:
//
//   - a full URL with a query string (http://127.0.0.1:<port>/callback?…)
//   - the URL-encoded form body DevEco posts (tempToken=…&siteId=1&code=…)
//   - a "Copy as cURL" block from bash (single-quoted) or from cmd/PowerShell
//     (caret-escaped: ^"…^"), whose --data-raw / --data-urlencode carries the form
//   - bare form fields, optionally with a leading "?"
func loginCallbackValues(raw string) (url.Values, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, fmt.Errorf("deveco login callback is empty")
	}
	// A copied cURL command: pull the form payload out of --data-raw/-d. A
	// Windows "Copy as cURL (cmd)" escapes quotes with ^, so normalize first.
	if strings.HasPrefix(text, "curl ") || strings.Contains(text, "curl ") {
		if body := curlDataPayload(normalizeCurlEscapes(text)); body != "" {
			text = body
		}
	}
	// A URL (relative or absolute) with a query string: use its query values.
	if strings.Contains(text, "?") && !strings.HasPrefix(text, "?") {
		if parsed, err := url.Parse(text); err == nil {
			if q := parsed.Query(); q.Get("code") != "" || q.Get("tempToken") != "" {
				return q, nil
			}
		}
	}
	text = strings.TrimPrefix(text, "?")
	values, err := url.ParseQuery(text)
	if err != nil {
		return nil, fmt.Errorf("deveco callback url is invalid")
	}
	return values, nil
}

// normalizeCurlEscapes turns a Windows "Copy as cURL (cmd)" or PowerShell
// block into the bash shape. cmd escapes a quote as ^" and a command
// separator as ^& (it also uses a trailing caret for line continuation);
// PowerShell escapes a quote as `". Without this the data payload keeps its
// ^" wrapper and an inner ^&, so the first field parses as tempToken="… and
// the siteId field parses as "1^".
func normalizeCurlEscapes(text string) string {
	if !strings.Contains(text, "^") && !strings.Contains(text, "`") {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '^':
			// cmd: the caret escapes the next character. A trailing caret
			// continues the line, so drop it with the newline it precedes.
			if i+1 < len(text) {
				next := text[i+1]
				if next == '\r' || next == '\n' {
					i++
					continue
				}
				if strings.ContainsRune(`"&|<>^()`, rune(next)) {
					out.WriteByte(next)
					i++
					continue
				}
			}
			out.WriteByte('^')
		case '`':
			// PowerShell: the backtick escapes the next character.
			if i+1 < len(text) && (text[i+1] == '"' || text[i+1] == '`' || text[i+1] == '\r' || text[i+1] == '\n') {
				if text[i+1] == '\r' || text[i+1] == '\n' {
					i++
					continue
				}
				out.WriteByte(text[i+1])
				i++
				continue
			}
			out.WriteByte('`')
		default:
			out.WriteByte(text[i])
		}
	}
	return out.String()
}

// curlDataPayload returns the body of a "Copy as cURL" command: the value of
// the last --data-raw / --data / -d flag, or the first --data-urlencode one.
func curlDataPayload(text string) string {
	fields := strings.Fields(text)
	for i := 0; i < len(fields); i++ {
		token := fields[i]
		for _, flag := range []string{"--data-raw", "--data", "-d", "--data-urlencode"} {
			if token == flag && i+1 < len(fields) {
				return unquoteCurlField(fields[i+1])
			}
			if strings.HasPrefix(token, flag+"=") {
				return unquoteCurlField(strings.TrimPrefix(token, flag+"="))
			}
		}
	}
	return ""
}

func unquoteCurlField(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
		value = value[1 : len(value)-1]
	}
	return value
}

// completeLogin turns a tempToken into the stored credential.
func (c *Client) completeLogin(ctx context.Context, accountID, tempToken string) error {
	// A tempToken can carry "&..."-suffixed extras; keep the first segment.
	if i := strings.IndexByte(tempToken, '&'); i >= 0 {
		tempToken = tempToken[:i]
	}
	jwtToken, err := c.fetchJWTToken(ctx, accountID, tempToken)
	if err != nil {
		return err
	}
	info, err := c.checkJWTToken(ctx, accountID, jwtToken, false)
	if err != nil {
		return err
	}
	if !info.Status || info.UserInfo == nil {
		return fmt.Errorf("deveco jwtToken check failed")
	}
	if national := strings.ToUpper(strings.TrimSpace(info.UserInfo.NationalCode)); national != "" && national != "CN" {
		return fmt.Errorf("deveco login unsupported region: only China site accounts are supported")
	}
	credential := Credential{
		Format:       CredentialFormat,
		JWTToken:     jwtToken,
		AccessToken:  strings.TrimSpace(info.UserInfo.AccessToken),
		RefreshToken: strings.TrimSpace(info.UserInfo.RefreshToken),
		ExpiresAt:    time.Now().Add(AccessTokenExpires).Unix(),
		IsRealName:   parseBoolLoose(info.UserInfo.RealName),
	}
	if payload, ok := parseJWTPayload(jwtToken); ok {
		credential.UserID = payload.userID
		credential.UserName = payload.userName
		credential.CountryCode = payload.nationalCode
		if payload.nationalCode == "" {
			credential.CountryCode = "CN"
		}
		if payload.isRealName != nil {
			credential.IsRealName = *payload.isRealName
		}
	}
	if credential.CountryCode == "" {
		credential.CountryCode = strings.ToUpper(strings.TrimSpace(info.UserInfo.NationalCode))
	}
	if err := c.saveCredential(ctx, accountID, credential); err != nil {
		return err
	}
	_ = c.store.Observe(ctx, accountID, credential.UserID, "ready", "", "")
	return nil
}

// fetchJWTToken exchanges a tempToken for the long-lived jwtToken.
func (c *Client) fetchJWTToken(ctx context.Context, accountID, tempToken string) (string, error) {
	query := url.Values{}
	query.Set("tempToken", tempToken)
	query.Set("site", "CN")
	query.Set("version", "1.0.0")
	query.Set("appid", AppID)
	raw, status, err := c.do(ctx, accountID, http.MethodGet, c.base()+tempTokenCheck+"?"+query.Encode(), nil,
		func(h http.Header) {
			h.Set("User-Agent", loginUserAgent)
			h.Set("accept-language", "zh-CN")
		})
	if err != nil {
		return "", err
	}
	if status >= 300 {
		return "", fmt.Errorf("deveco tempToken check: HTTP %d", status)
	}
	jwtToken := strings.TrimSpace(string(raw))
	if !ValidJWT(jwtToken) {
		return "", fmt.Errorf("deveco tempToken check returned an invalid jwtToken")
	}
	return jwtToken, nil
}

type jwtCheckResponse struct {
	Status   bool `json:"status"`
	UserInfo *struct {
		AccessToken  string          `json:"accessToken"`
		RefreshToken string          `json:"refreshToken"`
		NationalCode string          `json:"nationalCode"`
		RealName     json.RawMessage `json:"realName"`
	} `json:"userInfo"`
}

// checkJWTToken calls the jwtToken check endpoint. With refresh=true it
// returns a fresh access/refresh pair from the stored jwtToken.
func (c *Client) checkJWTToken(ctx context.Context, accountID, jwtToken string, refresh bool) (jwtCheckResponse, error) {
	refreshHeader := "false"
	if refresh {
		refreshHeader = "true"
	}
	raw, status, err := c.do(ctx, accountID, http.MethodGet, c.base()+jwtTokenCheckPath, nil,
		func(h http.Header) {
			h.Set("refresh", refreshHeader)
			h.Set("jwtToken", jwtToken)
			h.Set("User-Agent", loginUserAgent)
			h.Set("accept-language", "zh-CN")
		})
	if err != nil {
		return jwtCheckResponse{}, err
	}
	if status >= 300 {
		return jwtCheckResponse{}, fmt.Errorf("deveco jwtToken check: HTTP %d", status)
	}
	var out jwtCheckResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return jwtCheckResponse{}, fmt.Errorf("deveco jwtToken check: invalid json")
	}
	return out, nil
}

// Refresh renews the access/refresh pair from the stored jwtToken. The jwtToken
// itself expires too: its own exp in the past skips the network call.
func (c *Client) Refresh(ctx context.Context, accountID string, credential Credential) (Credential, error) {
	if strings.TrimSpace(credential.JWTToken) == "" {
		return credential, fmt.Errorf("deveco credential has no jwt token")
	}
	if payload, ok := parseJWTPayload(credential.JWTToken); ok && payload.expiresAt > 0 && time.Now().Unix() >= payload.expiresAt {
		return credential, fmt.Errorf("deveco jwtToken expired; re-login required")
	}
	info, err := c.checkJWTToken(ctx, accountID, credential.JWTToken, true)
	if err != nil {
		return credential, err
	}
	if !info.Status || info.UserInfo == nil || strings.TrimSpace(info.UserInfo.AccessToken) == "" {
		_ = c.store.Observe(ctx, accountID, credential.UserID, "login_required", "deveco session expired; re-login required", accounts.KindAuth)
		return credential, fmt.Errorf("deveco session expired; re-login required")
	}
	credential.AccessToken = strings.TrimSpace(info.UserInfo.AccessToken)
	if rt := strings.TrimSpace(info.UserInfo.RefreshToken); rt != "" {
		credential.RefreshToken = rt
	}
	credential.ExpiresAt = time.Now().Add(AccessTokenExpires).Unix()
	if len(info.UserInfo.RealName) > 0 {
		credential.IsRealName = parseBoolLoose(info.UserInfo.RealName)
	}
	if err := c.saveCredential(ctx, accountID, credential); err != nil {
		return credential, err
	}
	return credential, nil
}

type jwtPayload struct {
	userID       string
	userName     string
	nationalCode string
	expiresAt    int64
	isRealName   *bool
}

func parseJWTPayload(token string) (jwtPayload, bool) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return jwtPayload{}, false
	}
	enc := strings.ReplaceAll(strings.ReplaceAll(parts[1], "-", "+"), "_", "/")
	if pad := len(enc) % 4; pad != 0 {
		enc += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return jwtPayload{}, false
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return jwtPayload{}, false
	}
	out := jwtPayload{}
	if s, ok := m["userId"].(string); ok {
		out.userID = s
	}
	if s, ok := m["userName"].(string); ok {
		out.userName = s
	}
	if s, ok := m["nationalCode"].(string); ok {
		out.nationalCode = s
	}
	if f, ok := m["exp"].(float64); ok {
		out.expiresAt = int64(f)
	}
	if b, ok := m["isRealName"].(bool); ok {
		out.isRealName = &b
	}
	return out, true
}

func parseBoolLoose(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.EqualFold(strings.TrimSpace(s), "true")
	}
	return false
}

func randomSecret() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// loginUserAgent is the Chrome UA the upstream login client sends.
const loginUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
