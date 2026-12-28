// Package qauth implements Qoder gateway authentication, encryption, and HTTP
// client. Ported from EchoPing07/Qoder-2API-Go
// (https://github.com/EchoPing07/Qoder-2API-Go, commit
// 65a5ffff122fdbc165275a631459b9801f9e097a, auth/auth.go and auth/checkin.go),
// licensed under the MIT License (Copyright (c) 2026 EchoPing); see the NOTICE
// file in this directory. The ported surface: the cosy wire protocol (custom
// base64 + RSA + AES + MD5 signing), the COSY bearer construction, the
// PAT→jobToken exchange and refresh, /user/status, /model/list, OpenAPI
// quota/usage (CN + global OpenAPIToken), the SSE stream reader with idle
// watchdog, and the busy/auth/gateway error taxonomy. The daily check-in flow
// (internal/providers/qoder/checkin.go) follows auth/checkin.go's
// campaigns-list/claim structure.
//
// cli2api's existing internal/providers/qoder/cosy.go is a partial
// reimplementation used only by the chat-signing path; this package is the
// complete surface and is the canonical implementation going forward.
package qauth

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	cosySignatureHash "crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/google/uuid"
)

// --- Region Configuration ---

type RegionConfig struct {
	Name        string
	AuthBase    string
	ChatBase    string
	OpenAPIBase string
	// NeedsOpenAPIToken marks regions whose quota API does not accept the
	// COSY session token. Global (qoder.sh) requires a separate OpenAPI bearer
	// obtained via /api/v1/jobToken/exchange; CN accepts the COSY
	// securityOauthToken directly.
	NeedsOpenAPIToken bool
}

var CN = &RegionConfig{
	Name:        "cn",
	AuthBase:    "https://gateway.qoder.com.cn",
	ChatBase:    "https://gateway.qoder.com.cn",
	OpenAPIBase: "https://openapi.qoder.com.cn",
}

// Global is the international Qoder region (qoder.sh). Current qodercli
// routes inference through api2.qoder.sh; login stays on api1 and
// quota/billing go through openapi.qoder.sh with a separate OpenAPI bearer.
var Global = &RegionConfig{
	Name:              "global",
	AuthBase:          "https://api1.qoder.sh",
	ChatBase:          "https://api2.qoder.sh",
	OpenAPIBase:       "https://openapi.qoder.sh",
	NeedsOpenAPIToken: true,
}

// RegionByName maps a stored account region ("cn"/"global", empty = cn) to its
// configuration. Unknown values fall back to CN.
func RegionByName(name string) *RegionConfig {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "global", "intl", "international":
		return Global
	default:
		return CN
	}
}

func AuthURL(region *RegionConfig, path string) string {
	return region.AuthBase + path
}

func ModelListURL(region *RegionConfig) string {
	return region.ChatBase + "/algo/api/v2/model/list?Encode=1"
}

func OpenAPIURL(region *RegionConfig, path string) string {
	return region.OpenAPIBase + path
}

func FetchModelCatalog(ctx context.Context, sess *SessionContext, region *RegionConfig) (map[string]interface{}, error) {
	return CallGet(ctx, sess, ModelListURL(region))
}

// openAPIUserAgentVersion is the client version the global OpenAPI endpoints
// expect in the User-Agent header. It mirrors the pinned CLI.
const openAPIUserAgentVersion = CosyVersion

// --- Custom Encoding (Qoder Base64 variant) ---

const customAlphabet = "_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!"
const stdAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

var s2c [128]byte
var s2cOK [128]bool

func init() {
	for i := 0; i < 64; i++ {
		s := stdAlphabet[i]
		s2c[s] = customAlphabet[i]
		s2cOK[s] = true
	}
	s2c['='] = '$'
	s2cOK['='] = true
}

func Encode(plaintext []byte) string {
	std := base64.StdEncoding.EncodeToString(plaintext)
	n := len(std)
	a := n / 3
	rearranged := make([]byte, n)
	copy(rearranged[:a], std[n-a:])
	copy(rearranged[a:n-a], std[a:n-a])
	copy(rearranged[n-a:], std[:a])
	result := make([]byte, n)
	for i, ch := range rearranged {
		if ch >= 128 || !s2cOK[ch] {
			panic(fmt.Sprintf("char out of alphabet: %q", ch))
		}
		result[i] = s2c[ch]
	}
	return string(result)
}

// --- Request Signing ---

const appCode = "cosy"
const defaultSecret = "d2FyLCB3YXIgbmV2ZXIgY2hhbmdlcw=="

var secretValue string
var secretOnce sync.Once

func getSecret() string {
	secretOnce.Do(func() {
		secretValue = os.Getenv("QODER_SIGNATURE_SECRET")
		if secretValue == "" {
			secretValue = defaultSecret
		}
	})
	return secretValue
}

func CurrentDate() string {
	return time.Now().UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
}

func Sign(date string) string {
	s := appCode + "&" + getSecret() + "&" + date
	// nosemgrep: go.lang.security.audit.crypto.use_of_weak_crypto.use-of-md5 -- Qoder COSY protocol mandates MD5 for this wire signature.
	// #nosec G401 -- Legacy Qoder COSY wire signature; changing MD5 breaks authentication.
	h := cosySignatureHash.Sum([]byte(s))
	return fmt.Sprintf("%x", h)
}

// --- Bearer Construction ---

const serverPubKeyPEM = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc
4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l
6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17
XcW+ML9FoCI6AOvOzwIDAQAB
-----END PUBLIC KEY-----`

var rsaPubKey *rsa.PublicKey

func init() {
	block, _ := pem.Decode([]byte(serverPubKeyPEM))
	if block == nil {
		panic("failed to parse server public key PEM")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		panic(fmt.Sprintf("failed to parse server public key: %v", err))
	}
	rsaPubKey = pub.(*rsa.PublicKey)
}

type AuthIdentity struct {
	Name               string
	Aid                string
	UID                string
	YxUID              string
	OrganizationID     string
	OrganizationName   string
	UserType           string
	SecurityOauthToken string
	RefreshToken       string
}

type SessionContext struct {
	TempKey      []byte
	CosyKey      string
	Info         string
	Identity     AuthIdentity
	MachineID    string
	MachineToken string
	MachineType  string
}

func rsaEncrypt(tempKey []byte) ([]byte, error) {
	//lint:ignore SA1019 the Qoder qauth protocol requires RSA PKCS#1 v1.5 encryption; OAEP is not accepted by the upstream endpoint.
	return rsa.EncryptPKCS1v15(rand.Reader, rsaPubKey, tempKey)
}

func aesEncrypt(plain, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padLen := 16 - len(plain)%16
	padded := make([]byte, len(plain)+padLen)
	copy(padded, plain)
	for i := len(plain); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	encrypted := make([]byte, len(padded))
	mode := cipher.NewCBCEncrypter(block, key[:16])
	mode.CryptBlocks(encrypted, padded)
	return encrypted, nil
}

func md5Hex(s string) string {
	// nosemgrep: go.lang.security.audit.crypto.use_of_weak_crypto.use-of-md5 -- Qoder COSY protocol mandates MD5 for this wire signature.
	// #nosec G401 -- Legacy Qoder COSY wire signature; changing MD5 breaks authentication.
	h := cosySignatureHash.Sum([]byte(s))
	return fmt.Sprintf("%x", h)
}

type authPayloadStruct struct {
	Name               string `json:"name"`
	Aid                string `json:"aid"`
	UID                string `json:"uid"`
	YxUID              string `json:"yx_uid"`
	OrganizationID     string `json:"organization_id"`
	OrganizationName   string `json:"organization_name"`
	UserType           string `json:"user_type"`
	SecurityOauthToken string `json:"security_oauth_token"`
	RefreshToken       string `json:"refresh_token"`
}

func authPayloadJSON(identity AuthIdentity) []byte {
	p := authPayloadStruct(identity)
	b, err := marshalNoEscape(p)
	if err != nil {
		panic(err)
	}
	return b
}

// marshalNoEscape serializes v to compact JSON without HTML escaping,
// matching Python's json.dumps(v, separators=(",", ":")).
func marshalNoEscape(v interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func NewSession(identity AuthIdentity, machineID, machineToken, machineType string) *SessionContext {
	tempKey := []byte(uuid.New().String()[:16])
	encrypted, err := rsaEncrypt(tempKey)
	if err != nil {
		panic(err)
	}
	cosyKey := base64.StdEncoding.EncodeToString(encrypted)
	aesPlain := authPayloadJSON(identity)
	aesEncrypted, err := aesEncrypt(aesPlain, tempKey)
	if err != nil {
		panic(err)
	}
	info := base64.StdEncoding.EncodeToString(aesEncrypted)
	return &SessionContext{
		TempKey:      tempKey,
		CosyKey:      cosyKey,
		Info:         info,
		Identity:     identity,
		MachineID:    machineID,
		MachineToken: machineToken,
		MachineType:  machineType,
	}
}

func SignRequest(payloadB64, cosyKey, cosyDate, body, pathWithoutAlgo string) string {
	s := payloadB64 + "\n" + cosyKey + "\n" + cosyDate + "\n" + body + "\n" + pathWithoutAlgo
	return md5Hex(s)
}

type cosyPayloadStruct struct {
	CosyVersion string `json:"cosyVersion"`
	IdeVersion  string `json:"ideVersion"`
	Info        string `json:"info"`
	RequestID   string `json:"requestId"`
	Version     string `json:"version"`
}

func BuildPayloadB64(info string) string {
	p := cosyPayloadStruct{
		CosyVersion: CosyVersion,
		IdeVersion:  "",
		Info:        info,
		RequestID:   uuid.New().String(),
		Version:     "v1",
	}
	b, err := marshalNoEscape(p)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func ComposeBearer(payloadB64, sig string) string {
	return "Bearer COSY." + payloadB64 + "." + sig
}

// --- AuthError ---

type AuthError struct {
	StatusCode int
	Detail     string
}

func (e *AuthError) Error() string {
	s := fmt.Sprintf("HTTP %d", e.StatusCode)
	if e.Detail != "" {
		// Detail carries the raw upstream body, which includes userId and trace
		// ids. Error() is what the bridge logs, so redact it here: doing it at
		// every construction site instead would be easy to miss, and Detail
		// itself is kept raw for callers that classify the failure.
		s += " " + truncateErrorBody([]byte(e.Detail))
	}
	return s
}

// AuthFailure marks gateway 401/403 so runtime can call providers.IsAuthFailure
// without importing qoder/qauth.
func (e *AuthError) AuthFailure() bool { return e != nil }

// --- Gateway busy (queue/concurrency) errors ---

// errBodyCap bounds how much of an upstream error response is read for
// classification and reporting. The former 300-byte cap could truncate a
// 10605 envelope mid-JSON, making it unparseable and misclassifying the
// rejection as an auth failure.
const errBodyCap = 4 << 10 // 4 KiB

// QoderBusyCode is the gateway's business code for queue/admission-control
// rejections. It rides HTTP 401/403 envelopes (and in-stream frames with a
// matching statusCodeValue) even though the session is perfectly valid:
//
//	{"code":"10605","message":"{\"isQueued\":false,...,\"retryAfterSeconds\":2,...}"}
//
// Treating it as an auth failure causes a pointless token refresh followed
// by an immediate retry that slams into the same concurrency window.
const QoderBusyCode = "10605"

// BusyError is a gateway queue/concurrency rejection (business code 10605).
// The session is valid; the request was refused by admission control and may
// succeed after RetryAfter.
type BusyError struct {
	StatusCode int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (e *BusyError) Error() string {
	s := fmt.Sprintf("gateway busy (%s): %s", e.Code, e.Message)
	if e.RetryAfter > 0 {
		s += fmt.Sprintf(" (retry after %s)", e.RetryAfter)
	}
	return s
}

// --- Generic upstream errors ---

// UpstreamError describes a non-2xx gateway response outside the dedicated
// session (AuthError) and admission-control (BusyError) categories. It
// preserves the HTTP status and the truncated response body so the chat
// handler can map the rejection back to the client with the real status and
// message instead of collapsing everything into an opaque 500. Typical
// sources: parameter rejections (400, e.g. an unsupported max_tokens range
// or reasoning tier) and gateway faults (5xx).
//
// RetryAfter carries the gateway's numeric Retry-After header when the
// rejection came with one (429); 0 means absent/unparseable, and the client
// response then simply omits the header.
type UpstreamError struct {
	StatusCode int
	Body       string
	RetryAfter time.Duration
}

func (e *UpstreamError) Error() string {
	if e.StatusCode == StatusClientVersionTooLow {
		return fmt.Sprintf("gateway HTTP 430: client version too low, upgrade required: %s", e.Body)
	}
	return fmt.Sprintf("gateway HTTP %d: %s", e.StatusCode, e.Body)
}

// retryAfterHeader parses a numeric Retry-After response header into a
// duration. The HTTP-date form and unparsable/non-positive values yield 0;
// only 429 rejections are expected to carry the header at all.
func retryAfterHeader(h string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || secs <= 0 {
		return 0
	}
	return time.Duration(secs) * time.Second
}

// busyMeta extracts retryAfterSeconds from the nested JSON message carried
// inside a 10605 payload, if present.
func busyMeta(msg string) time.Duration {
	var meta struct {
		RetryAfterSeconds int `json:"retryAfterSeconds"`
	}
	if strings.HasPrefix(strings.TrimSpace(msg), "{") && json.Unmarshal([]byte(msg), &meta) == nil && meta.RetryAfterSeconds > 0 {
		return time.Duration(meta.RetryAfterSeconds) * time.Second
	}
	return 0
}

// maxBusyMessageRunes caps the upstream-provided busy message echoed into
// logs and client-facing error bodies.
const maxBusyMessageRunes = 512

func truncateBusyMessage(s string) string {
	r := []rune(s)
	if len(r) <= maxBusyMessageRunes {
		return s
	}
	return string(r[:maxBusyMessageRunes]) + "…"
}

// maxErrorBodyChars caps how much of an upstream error body is embedded in an
// error message. The account loop logs these at WARN, so the payload must not
// reach the log verbatim: the quota response carries userId and trace ids.
const maxErrorBodyChars = 200

// redactedErrorKeys are JSON keys whose values are stripped from an upstream
// error body before it is embedded in an error message. Truncation alone is not
// enough: these fields sit near the start of the real payload.
var redactedErrorKeys = []string{"userId", "userType", "traceId", "traceID", "requestId"}

// truncateErrorBody returns a short, single-line, identity-free prefix of an
// upstream error body for embedding in an error message. Identity-valued JSON
// keys are replaced before the length cap, so a short-but-sensitive payload does
// not slip through as-is.
func truncateErrorBody(body []byte) string {
	s := strings.TrimSpace(string(body))
	for _, key := range redactedErrorKeys {
		s = redactJSONValue(s, key)
	}
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	if len(s) <= maxErrorBodyChars {
		return s
	}
	// Cut on a rune boundary: a byte-wise slice through a multi-byte character
	// yields an invalid string, which then reaches the log garbage-escaped.
	cut := maxErrorBodyChars
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// redactJSONValue replaces the value of a JSON field with "[REDACTED]". It works
// on the raw text (the body may not even be valid JSON), which is exactly the
// shape an upstream error page takes. A missing field is a no-op. The scan
// resumes after the replacement so a value is never rescanned.
//
// Whitespace around the colon is accepted because upstreams pretty-print
// (`"userId" : "..."`), and a missing closing quote is handled because a
// truncated response body is a realistic case: matching only the compact form
// would leak the identity value in both.
func redactJSONValue(s, key string) string {
	needle := `"` + key + `"`
	var out strings.Builder
	for {
		keyStart := strings.Index(s, needle)
		if keyStart < 0 {
			break
		}
		valueStart, ok := jsonValueStart(s, keyStart+len(needle))
		if !ok {
			// The key is not a field name here (e.g. it appears inside a string
			// value). Emit it unchanged and keep scanning past it.
			out.WriteString(s[:keyStart+len(needle)])
			s = s[keyStart+len(needle):]
			continue
		}
		out.WriteString(s[:valueStart])
		if s[valueStart] == '"' {
			out.WriteString(`"[REDACTED]"`)
		} else {
			out.WriteString("[REDACTED]")
		}
		s = s[jsonValueEnd(s, valueStart):]
	}
	out.WriteString(s)
	return out.String()
}

// jsonValueStart returns the index of the value's first byte, delimiter
// included: the opening quote for a string, the first character for a scalar.
// Everything before it (the key, whitespace, the colon) is copied verbatim. It
// reports false when the text after the key is not a `: <value>` pair.
func jsonValueStart(s string, from int) (int, bool) {
	i := from
	for i < len(s) && isJSONSpace(s[i]) {
		i++
	}
	if i >= len(s) || s[i] != ':' {
		return 0, false
	}
	i++
	for i < len(s) && isJSONSpace(s[i]) {
		i++
	}
	if i >= len(s) {
		return 0, false
	}
	return i, true
}

// jsonValueEnd returns the index of the first byte PAST the value starting at
// start. For a string that is one past its closing quote; for a scalar it is the
// next JSON delimiter. A string whose closing quote is missing (a truncated
// response) is treated as running to the end of the text so its content cannot
// leak.
func jsonValueEnd(s string, start int) int {
	if s[start] == '"' {
		for i := start + 1; i < len(s); i++ {
			if s[i] == '\\' {
				i++ // skip the escaped byte
				continue
			}
			if s[i] == '"' {
				return i + 1
			}
		}
		return len(s) // unterminated value: redact through the end
	}
	for i := start; i < len(s); i++ {
		switch s[i] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return i
		}
	}
	return len(s)
}

// isJSONSpace reports whether b is insignificant whitespace between JSON tokens.
func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// busyCodeOf normalizes a JSON "code" field that may arrive as a string
// ("10605") or a number (10605).
func busyCodeOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil && n == float64(int64(n)) {
		return strconv.FormatInt(int64(n), 10)
	}
	return ""
}

// ParseBusyEnvelope returns the queue/concurrency rejection carried by an
// upstream error body, or nil. Only 401/403/429 envelopes are considered.
func ParseBusyEnvelope(statusCode int, body []byte) *BusyError {
	switch statusCode {
	case 401, 403, 429:
		return busyFromAuthEnvelope(statusCode, body)
	}
	return nil
}

// StatusClientVersionTooLow is Qoder's hard gate for outdated clients.
const StatusClientVersionTooLow = 430

// busyFromAuthEnvelope parses a 401/403 response body and returns a
// BusyError when it is a queue/concurrency rejection rather than an auth
// failure. Bodies seen in the wild are prefixed with an upstream status
// ("403 {..."), so decoding starts at the first '{'.
func busyFromAuthEnvelope(statusCode int, body []byte) *BusyError {
	s := strings.TrimSpace(string(body))
	if i := strings.IndexByte(s, '{'); i > 0 {
		s = s[i:]
	}
	var outer struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
	}
	if json.Unmarshal([]byte(s), &outer) != nil || busyCodeOf(outer.Code) != QoderBusyCode {
		return nil
	}
	busy := &BusyError{StatusCode: statusCode, Code: QoderBusyCode}
	if outer.Message != "" {
		busy.Message = truncateBusyMessage(outer.Message)
		busy.RetryAfter = busyMeta(outer.Message)
	}
	return busy
}

// --- Signature API Client ---

func commonHeaders(machineID, machineToken, machineType, date, sig string) http.Header {
	h := http.Header{}
	h.Set("cosy-machinetoken", machineToken)
	h.Set("cosy-machinetype", machineType)
	h.Set("login-version", "v2")
	h.Set("appcode", appCode)
	h.Set("accept", "application/json")
	h.Set("accept-encoding", "identity")
	h.Set("cosy-version", CosyVersion)
	h.Set("cosy-clienttype", "5")
	h.Set("date", date)
	h.Set("signature", sig)
	h.Set("content-type", "application/json")
	h.Set("cosy-machineid", machineID)
	return h
}

type proxyContextKey struct{}

// WithProxyURL attaches an Effective proxy setting for egress HTTP in this package.
func WithProxyURL(ctx context.Context, raw string) context.Context {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ctx
	}
	return context.WithValue(ctx, proxyContextKey{}, raw)
}

func proxyURLFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	raw, _ := ctx.Value(proxyContextKey{}).(string)
	return strings.TrimSpace(raw)
}

// HTTPClient returns a short-lived client. When ctx carries WithProxyURL, the
// egress proxy comes from core/transport.Factory.
func HTTPClient(ctx context.Context, timeout time.Duration) *http.Client {
	// Match checkin: do not follow redirects (Cosy-* headers survive host changes).
	base := providers.NewHTTPClientWithRedirect(timeout, func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	})
	client, err := transport.Default().ClientWithBase(base, proxyURLFrom(ctx))
	if err != nil || client == nil {
		return providers.ApplyCloudDialGuard(base)
	}
	return providers.ApplyCloudDialGuard(client)
}

func postEncoded(ctx context.Context, urlStr string, obj interface{}, machineID, machineToken, machineType string) (map[string]interface{}, error) {
	date := CurrentDate()
	sig := Sign(date)
	plain, err := marshalNoEscape(obj)
	if err != nil {
		return nil, err
	}
	body := Encode(plain)
	headers := commonHeaders(machineID, machineToken, machineType, date, sig)
	applyClientFingerprint(headers, urlStr, "", false)

	req, err := http.NewRequestWithContext(ctx, "POST", urlStr, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = headers

	client := HTTPClient(ctx, 15*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, errBodyCap))
		drainBody(resp.Body)
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			if busy := busyFromAuthEnvelope(resp.StatusCode, detail); busy != nil {
				return nil, busy
			}
			return nil, &AuthError{StatusCode: resp.StatusCode, Detail: string(detail)}
		}
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Body: string(truncateErrorBody(detail)), RetryAfter: retryAfterHeader(resp.Header.Get("Retry-After"))}
	}

	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	return result, nil
}

type jobTokenInnerStruct struct {
	PersonalToken      string          `json:"personalToken"`
	SecurityOauthToken string          `json:"securityOauthToken"`
	RefreshToken       string          `json:"refreshToken"`
	NeedRefresh        bool            `json:"needRefresh"`
	AuthInfo           json.RawMessage `json:"authInfo"`
}

type jobTokenOuterStruct struct {
	Payload       string `json:"payload"`
	EncodeVersion string `json:"encodeVersion"`
}

var emptyJSON = json.RawMessage("{}")

func requestJobToken(ctx context.Context, personalToken, refreshToken, securityOauthToken string, needRefresh bool, machineID, machineToken, machineType string, region *RegionConfig) (map[string]interface{}, error) {
	urlStr := AuthURL(region, "/algo/api/v3/user/jobToken?Encode=1")
	inner := jobTokenInnerStruct{
		PersonalToken:      personalToken,
		SecurityOauthToken: securityOauthToken,
		RefreshToken:       refreshToken,
		NeedRefresh:        needRefresh,
		AuthInfo:           emptyJSON,
	}
	innerJSON, err := marshalNoEscape(inner)
	if err != nil {
		return nil, err
	}
	outer := jobTokenOuterStruct{
		Payload:       string(innerJSON),
		EncodeVersion: "1",
	}
	return postEncoded(ctx, urlStr, outer, machineID, machineToken, machineType)
}

func ExchangeJobToken(ctx context.Context, personalToken, machineID, machineToken, machineType string, region *RegionConfig) (map[string]interface{}, error) {
	if region == nil {
		region = CN
	}
	return requestJobToken(ctx, personalToken, "", "", false, machineID, machineToken, machineType, region)
}

func RefreshJobToken(ctx context.Context, personalToken, refreshToken, securityOauthToken, machineID, machineToken, machineType string, region *RegionConfig) (map[string]interface{}, error) {
	if region == nil {
		region = CN
	}
	return requestJobToken(ctx, personalToken, refreshToken, securityOauthToken, true, machineID, machineToken, machineType, region)
}

// --- Account status (subscription tier + billing cycle) ---

// userStatusInnerStruct is the /user/status payload. Field order MUST match
// the official client's dict insertion order for signature compatibility.
// Only userId is populated; the token fields are sent empty because this call
// is authenticated by the machine-identity signature, not by the session.
type userStatusInnerStruct struct {
	UserID             string          `json:"userId"`
	PersonalToken      string          `json:"personalToken"`
	SecurityOauthToken string          `json:"securityOauthToken"`
	RefreshToken       string          `json:"refreshToken"`
	NeedRefresh        bool            `json:"needRefresh"`
	AuthInfo           json.RawMessage `json:"authInfo"`
}

// AccountStatus combines identity metadata from the gateway status endpoint
// with the authoritative allowance returned by Qoder OpenAPI. NextResetAtMs is
// the moment the current subscription allowance expires and refreshes.
type AccountStatus struct {
	// UserType is the account's real tier as reported by the gateway
	// ("teams", "personal_standard", ...). The jobToken response does NOT
	// carry this field, so callers must not infer it from there.
	UserType string
	// Plan is the raw plan identifier ("PLAN_TIER_TEAM", ...).
	Plan string
	// UserTag is the human-facing plan label ("Teams", ...).
	UserTag string
	// OrgName is the organization the account belongs to ("" for personal).
	OrgName string
	// NextResetAtMs is the subscription refresh instant in epoch millis.
	// 0 means the gateway did not report one.
	NextResetAtMs int64
	// IsQuotaExceeded reports whether the account is currently out of
	// allowance. Once quota usage has been fetched, this is the OpenAPI
	// verdict used by the official client rather than the reduced gateway
	// status field.
	IsQuotaExceeded      bool
	TotalUsagePercentage float64
	UserQuota            *Quota
	AddOnQuota           *Quota
	OrgResourcePackage   *OrgResourcePackage
}

// Quota is an authoritative credit allowance returned by Qoder OpenAPI.
// Percentage is a ratio in [0,1], matching the official client payload.
type Quota struct {
	Total      float64 `json:"total"`
	Used       float64 `json:"used"`
	Remaining  float64 `json:"remaining"`
	Percentage float64 `json:"percentage"`
	Unit       string  `json:"unit"`
	DetailURL  string  `json:"detailUrl,omitempty"`
}

// OrgResourcePackage is the shared organization credit pool. Available is
// authoritative: a positive cap does not necessarily mean the current member
// may consume it.
type OrgResourcePackage struct {
	Used       float64 `json:"used"`
	Cap        float64 `json:"cap"`
	Remaining  float64 `json:"remaining"`
	Percentage float64 `json:"percentage"`
	Available  bool    `json:"available"`
	Unit       string  `json:"unit"`
}

// QuotaUsage is the full cycle-scoped allowance returned by the same OpenAPI
// endpoint used by the official client's /usage view.
type QuotaUsage struct {
	UserID               string              `json:"userId"`
	UserType             string              `json:"userType"`
	UsageType            string              `json:"usageType"`
	TotalUsagePercentage float64             `json:"totalUsagePercentage"`
	IsQuotaExceeded      bool                `json:"isQuotaExceeded"`
	ExpiresAtMs          int64               `json:"expiresAt"`
	UpgradeURL           string              `json:"upgradeUrl"`
	UserQuota            *Quota              `json:"userQuota"`
	AddOnQuota           *Quota              `json:"addOnQuota,omitempty"`
	OrgResourcePackage   *OrgResourcePackage `json:"orgResourcePackage,omitempty"`
	IsPlanQuotaProrated  bool                `json:"isPlanQuotaProrated"`
}

// FetchUserStatus queries the account's subscription state.
//
// The endpoint is authenticated by the machine-identity signature only (no
// bearer session), so it is safe to call right after a jobToken exchange and
// before any session is constructed.
func FetchUserStatus(ctx context.Context, userID, machineID, machineToken, machineType string, region *RegionConfig) (map[string]interface{}, error) {
	if region == nil {
		region = CN
	}
	urlStr := AuthURL(region, "/algo/api/v3/user/status?Encode=1")
	inner := userStatusInnerStruct{
		UserID:      userID,
		NeedRefresh: false,
		AuthInfo:    emptyJSON,
	}
	innerJSON, err := marshalNoEscape(inner)
	if err != nil {
		return nil, err
	}
	outer := jobTokenOuterStruct{
		Payload:       string(innerJSON),
		EncodeVersion: "1",
	}
	return postEncoded(ctx, urlStr, outer, machineID, machineToken, machineType)
}

// FetchQuotaUsage retrieves the authoritative current-cycle allowance used by
// the official /usage view. The bearer is the securityOauthToken returned by
// the existing jobToken exchange; no additional token rotation is required.
func FetchQuotaUsage(ctx context.Context, bearer string, region *RegionConfig) (*QuotaUsage, error) {
	if bearer == "" {
		return nil, fmt.Errorf("quota usage requires a security OAuth token")
	}
	if region == nil {
		region = CN
	}
	urlStr := OpenAPIURL(region, "/api/v2/quota/usage")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)

	started := time.Now()
	log.Printf("[auth] OpenAPI request: method=GET url=%s headers={Accept: application/json, Authorization: Bearer [REDACTED]} body=<empty>", urlStr)
	resp, err := HTTPClient(ctx, 15*time.Second).Do(req)
	if err != nil {
		log.Printf("[auth] OpenAPI request failed: method=GET url=%s duration=%s error=%v", urlStr, time.Since(started), err)
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	log.Printf("[auth] OpenAPI response: method=GET url=%s status=%d duration=%s",
		urlStr, resp.StatusCode, time.Since(started))
	if resp.StatusCode != http.StatusOK {
		// The body is redacted and truncated before it reaches the error: the
		// account loop logs this at WARN, and the quota payload carries the
		// account's userId and trace ids. The status alone identifies the failure.
		return nil, fmt.Errorf("quota usage returned HTTP %d: %s", resp.StatusCode, truncateErrorBody(body))
	}
	var usage QuotaUsage
	if err := json.Unmarshal(body, &usage); err != nil {
		return nil, fmt.Errorf("decode quota usage: %w", err)
	}
	if usage.UserID == "" || usage.UserQuota == nil {
		return nil, fmt.Errorf("quota usage response shape unexpected")
	}
	return &usage, nil
}

// --- OpenAPI bearer (regions whose quota API rejects the COSY token) ---

// OpenAPIToken is the bearer pair minted by the OpenAPI jobToken exchange. The
// global region's quota/usage endpoint rejects the COSY securityOauthToken, so
// it needs this separately-issued token (and its refresh token) instead.
type OpenAPIToken struct {
	Token        string
	RefreshToken string
	// ExpiresAtMs is the token expiry in epoch millis (0 when unreported).
	ExpiresAtMs int64
}

// openAPITokenResponse is the wire shape of /api/v1/jobToken/exchange and
// /api/v1/jobToken/refresh. expires_at is an RFC3339 string on the observed
// global endpoint, while expires_in (milliseconds) is the fallback.
type openAPITokenResponse struct {
	Token              string      `json:"token"`
	AccessToken        string      `json:"access_token"`
	DeviceToken        string      `json:"device_token"`
	RefreshToken       string      `json:"refresh_token"`
	ExpiresAt          interface{} `json:"expires_at"`
	ExpiresIn          int64       `json:"expires_in"`
	RefreshTokenExpire interface{} `json:"refresh_token_expires_at"`
}

func (r openAPITokenResponse) token() string {
	if r.Token != "" {
		return r.Token
	}
	if r.AccessToken != "" {
		return r.AccessToken
	}
	return r.DeviceToken
}

// expiryMs resolves the absolute expiry from expires_at (RFC3339 string or
// epoch millis) with expires_in (milliseconds) as a fallback.
func (r openAPITokenResponse) expiryMs() int64 {
	switch v := r.ExpiresAt.(type) {
	case string:
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t.UnixMilli()
		}
	case float64:
		if v > 0 {
			return int64(v)
		}
	}
	if r.ExpiresIn > 0 {
		return time.Now().Add(time.Duration(r.ExpiresIn) * time.Millisecond).UnixMilli()
	}
	return 0
}

func openAPITokenRequest(ctx context.Context, urlStr string, payload interface{}, region *RegionConfig) (*OpenAPIToken, error) {
	plain, err := marshalNoEscape(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, urlStr, bytes.NewReader(plain))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "qoder/"+openAPIUserAgentVersion)

	resp, err := HTTPClient(ctx, 15*time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("openapi token endpoint HTTP %d: %s", resp.StatusCode, truncateErrorBody(body))
	}
	var parsed openAPITokenResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode openapi token: %w", err)
	}
	tok := parsed.token()
	if tok == "" {
		return nil, fmt.Errorf("openapi token response carried no token")
	}
	return &OpenAPIToken{Token: tok, RefreshToken: parsed.RefreshToken, ExpiresAtMs: parsed.expiryMs()}, nil
}

// ExchangeOpenAPIToken mints an OpenAPI bearer from a personal access token.
// Used by regions flagged NeedsOpenAPIToken.
func ExchangeOpenAPIToken(ctx context.Context, personalToken string, region *RegionConfig) (*OpenAPIToken, error) {
	if region == nil {
		region = CN
	}
	urlStr := OpenAPIURL(region, "/api/v1/jobToken/exchange")
	return openAPITokenRequest(ctx, urlStr, map[string]string{"personal_token": personalToken}, region)
}

// RefreshOpenAPIToken rotates an OpenAPI bearer using its refresh token.
func RefreshOpenAPIToken(ctx context.Context, refreshToken string, region *RegionConfig) (*OpenAPIToken, error) {
	if region == nil {
		region = CN
	}
	urlStr := OpenAPIURL(region, "/api/v1/jobToken/refresh")
	return openAPITokenRequest(ctx, urlStr, map[string]string{"refresh_token": refreshToken}, region)
}

// ParseAccountStatus converts a raw /user/status response into AccountStatus.
// It returns false when the response carries no recognizable account fields,
// letting callers keep any previously cached state instead of zeroing it out.
func ParseAccountStatus(raw map[string]interface{}) (AccountStatus, bool) {
	if raw == nil {
		return AccountStatus{}, false
	}
	userType, _ := raw["userType"].(string)
	plan, _ := raw["plan"].(string)
	if userType == "" && plan == "" && raw["nextResetAt"] == nil {
		return AccountStatus{}, false
	}
	st := AccountStatus{
		UserType: userType,
		Plan:     plan,
	}
	st.UserTag, _ = raw["userTag"].(string)
	st.OrgName, _ = raw["orgName"].(string)
	st.NextResetAtMs = toInt64Ms(raw["nextResetAt"])
	st.IsQuotaExceeded, _ = raw["isQuotaExceeded"].(bool)
	return st, true
}

// toInt64Ms coerces an epoch-millis field arriving as a JSON number.
func toInt64Ms(v interface{}) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}

// drainBody reads and discards the remaining response body (up to a cap) so
// the underlying TCP connection can be returned to the pool for reuse.
// Must be called before resp.Body.Close() on error paths where the body was
// only partially read.
func drainBody(body io.Reader) {
	// Best-effort drain for connection reuse; the body is closed by the caller.
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 1<<20))
}

// --- Bearer API Client ---

func makeCommonHeaders(sess *SessionContext, date, bearer, accept string) http.Header {
	h := http.Header{}
	h.Set("cosy-data-policy", "agree")
	h.Set("content-type", "application/json")
	h.Set("cosy-machinetype", sess.MachineType)
	h.Set("cosy-clienttype", "5")
	h.Set("cosy-date", date)
	h.Set("cosy-user", sess.Identity.UID)
	h.Set("cosy-key", sess.CosyKey)
	h.Set("accept", accept)
	h.Set("authorization", bearer)
	h.Set("accept-encoding", "identity")
	h.Set("cosy-version", CosyVersion)
	h.Set("cosy-machineid", sess.MachineID)
	h.Set("cosy-machinetoken", sess.MachineToken)
	h.Set("login-version", "v2")
	applyCosyBusinessHeaders(h)
	return h
}

func buildBearer(sess *SessionContext, date, body, pathSig string) string {
	payloadB64 := BuildPayloadB64(sess.Info)
	sig := SignRequest(payloadB64, sess.CosyKey, date, body, pathSig)
	return ComposeBearer(payloadB64, sig)
}

func sigPath(fullURL string) string {
	u, err := url.Parse(fullURL)
	if err != nil {
		return fullURL
	}
	path := u.Path
	path = strings.TrimPrefix(path, "/algo")
	return path
}

func CallGet(ctx context.Context, sess *SessionContext, fullURL string) (map[string]interface{}, error) {
	return call(ctx, sess, "GET", fullURL, nil, nil)
}

func call(ctx context.Context, sess *SessionContext, method, fullURL string, jsonBody map[string]interface{}, extraHeaders map[string]string) (map[string]interface{}, error) {
	pathSig := sigPath(fullURL)
	body := ""
	if jsonBody != nil {
		plain, err := marshalNoEscape(jsonBody)
		if err != nil {
			return nil, err
		}
		body = Encode(plain)
	}
	date := strconv.FormatInt(time.Now().Unix(), 10)
	bearer := buildBearer(sess, date, body, pathSig)
	headers := makeCommonHeaders(sess, date, bearer, "application/json")
	applyClientFingerprint(headers, fullURL, sess.Identity.UID, false)
	for k, v := range extraHeaders {
		headers.Set(k, v)
	}

	var reqBody io.Reader
	if body != "" {
		reqBody = strings.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, reqBody)
	if err != nil {
		return nil, err
	}
	req.Header = headers

	client := HTTPClient(ctx, 30*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, errBodyCap))
		drainBody(resp.Body)
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			if busy := busyFromAuthEnvelope(resp.StatusCode, detail); busy != nil {
				return nil, busy
			}
			return nil, &AuthError{StatusCode: resp.StatusCode, Detail: string(detail)}
		}
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Body: string(truncateErrorBody(detail)), RetryAfter: retryAfterHeader(resp.Header.Get("Retry-After"))}
	}

	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	return result, nil
}
